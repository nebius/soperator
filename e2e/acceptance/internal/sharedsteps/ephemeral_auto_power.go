package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cucumber/godog"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	ephemeralAutoPowerJobName = "e2e-ephemeral-auto-power"
	fluxNodeSetsRelease       = "flux-system-soperator-fluxcd-nodesets"
	// ephemeralConfigTimeout bounds a Flux values change reaching the NodeSet, and Slurm applying the NodeSet.
	ephemeralConfigTimeout = 15 * time.Minute
)

// EphemeralAutoPower covers Slurm powering the workers of an ephemeral NodeSet down when idle and up for jobs,
// after automatic power management is turned on for the NodeSet through the Flux values.
type EphemeralAutoPower struct {
	info    *framework.ClusterInfo
	runtime framework.Runtime
	slurm   *framework.SlurmClient
	kubectl *framework.KubectlClient

	nodeSet            kubeobjects.NodeSet
	workers            []string
	podUIDs            map[string]types.UID
	originalNodeConfig kubeobjects.NodeSetNodeConfig
	// originalSuspendTimes is the SuspendTime Slurm applied to each worker before the change.
	originalSuspendTimes map[string]string
	override             *fluxValuesOverride
	job                  framework.SbatchJob
	drainedWorker        string
	jobIDs               []string
	// changed means the scenario may have left workers powered down or drained.
	changed bool
}

func NewEphemeralAutoPower(
	info *framework.ClusterInfo,
	runtime framework.Runtime,
	slurm *framework.SlurmClient,
	kubectl *framework.KubectlClient,
) *EphemeralAutoPower {
	return &EphemeralAutoPower{info: info, runtime: runtime, slurm: slurm, kubectl: kubectl}
}

func (s *EphemeralAutoPower) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^every worker of an ephemeral NodeSet is selected$`, s.selectNodeSet)
	sc.Step(`^automatic power management is turned on for the selected NodeSet$`, s.turnOn)
	sc.Step(`^the selected workers power down by themselves$`, s.waitForPoweredDownWorkers)
	sc.Step(`^a job that needs every selected worker is submitted$`, s.submitJob)
	sc.Step(`^the selected workers power up and run the job$`, s.waitForJobOnWorkers)
	sc.Step(`^the job on the selected workers is cancelled$`, s.cancelJob)
	sc.Step(`^a powered down selected worker is drained and a job targets it$`, s.drainAndTargetWorker)
	sc.Step(`^the drained worker stays powered down and the job stays pending$`, s.waitForPendingJobOnDrainedWorker)
}

func (s *EphemeralAutoPower) CleanupAndReset(ctx context.Context) {
	if len(s.jobIDs) > 0 || s.override != nil || s.changed {
		// Job cancellation, the override restore, Slurm applying it, then the power-down and return-to-service waits.
		cleanupCtx, cancel := context.WithTimeout(ctx,
			10*time.Minute+fluxValuesRestoreTimeout+2*ephemeralConfigTimeout+2*ephemeralPowerTimeout)
		defer cancel()
		err := cancelOwnedJobs(cleanupCtx, s.runtime, s.slurm, s.jobIDs)
		if s.override != nil {
			err = errors.Join(err, s.restoreConfiguration(cleanupCtx))
		}
		if s.changed {
			err = errors.Join(err, restorePoweredUpWorkers(cleanupCtx, s.runtime, s.slurm, s.workers))
		}
		if err != nil {
			err = fmt.Errorf("restore NodeSet %s and its workers %v: %w", s.nodeSet.Metadata.Name, s.workers, err)
			s.runtime.Logf("cleanup: %v", err)
			framework.RecordWorkerCleanupError(ctx, err)
		}
	}
	*s = EphemeralAutoPower{info: s.info, runtime: s.runtime, slurm: s.slurm, kubectl: s.kubectl}
}

func (s *EphemeralAutoPower) selectNodeSet(ctx context.Context) error {
	nodeSets, err := listClusterNodeSets(ctx, s.kubectl, s.info.SlurmClusterName)
	if err != nil {
		return err
	}
	nodeSet, found := pickNodeSet(nodeSets, isEphemeralNodeSet)
	if !found {
		s.runtime.Logf("acceptance: no ephemeral NodeSet with workers, skipping scenario")
		return godog.ErrSkip
	}
	s.nodeSet = nodeSet
	s.workers = nodeSetWorkerNames(nodeSet)

	nodes, err := s.slurm.NodeInfosNoRetries(ctx, s.workers)
	if err != nil {
		return err
	}
	var poweredDown []string
	for _, node := range nodes {
		if node.HasStateFlag("POWERED_DOWN") {
			poweredDown = append(poweredDown, node.Name)
		}
	}
	if len(poweredDown) > 0 {
		s.runtime.Logf("Ephemeral automatic power: powering up workers %v before the scenario", poweredDown)
		s.changed = true
		if _, err := s.runtime.Controller().RunWithDefaultRetry(ctx, slurmPowerCommand(powerActionUp, poweredDown...)); err != nil {
			return fmt.Errorf("power up workers %v: %w", poweredDown, err)
		}
	}

	observation, err := waitForEphemeralPower(ctx, s.runtime, s.kubectl, s.slurm, s.nodeSet, s.workers,
		fmt.Sprintf("workers %v of NodeSet %s to be idle in ready pods", s.workers, nodeSet.Metadata.Name),
		func(_ context.Context, observation ephemeralPowerObservation) error {
			return ephemeralProblems(s.workers, func(worker string) string {
				if problem := observation.inServiceProblem(worker, ""); problem != "" {
					return problem
				}
				if node := observation.nodes[worker]; !node.IsIdle() || node.HasStateFlag("COMPLETING") {
					return fmt.Sprintf("Slurm node %s has state=%s, expected an idle node", worker, node.State)
				}
				return ""
			}, observation.powerStateReadyProblem())
		})
	if err != nil {
		return err
	}
	s.originalNodeConfig = observation.nodeSet.Spec.NodeConfig
	s.originalSuspendTimes = make(map[string]string, len(s.workers))
	s.podUIDs = make(map[string]types.UID, len(s.workers))
	for _, worker := range s.workers {
		suspendTime := observation.nodes[worker].SuspendTime
		if suspendTime == "" {
			return fmt.Errorf("read SuspendTime of Slurm node %s", worker)
		}
		s.originalSuspendTimes[worker] = suspendTime
		s.podUIDs[worker] = observation.pods[worker].UID
	}
	s.runtime.Logf("Ephemeral automatic power: selected NodeSet %s workers %v, nodeConfig %s, SuspendTime %v",
		nodeSet.Metadata.Name, s.workers, formatNodeConfig(s.originalNodeConfig), s.originalSuspendTimes)
	return nil
}

func (s *EphemeralAutoPower) turnOn(ctx context.Context) error {
	s.override = newFluxValuesOverride(s.runtime, s.info.TargetSoperatorVersion)
	s.changed = true
	if err := s.override.setNodeConfig(ctx, s.nodeSet.Metadata.Name, map[string]any{
		"autoResume":         true,
		"autoSuspendSeconds": 0,
	}); err != nil {
		return err
	}
	want := kubeobjects.NodeSetNodeConfig{AutoResume: new(true), AutoSuspendSeconds: new(int32(0))}
	if err := s.waitForNodeConfig(ctx, want); err != nil {
		return err
	}
	suspendTimes := make(map[string]string, len(s.workers))
	for _, worker := range s.workers {
		suspendTimes[worker] = "0"
	}
	return s.waitForSuspendTimes(ctx, suspendTimes)
}

func (s *EphemeralAutoPower) waitForPoweredDownWorkers(ctx context.Context) error {
	_, err := waitForEphemeralPower(ctx, s.runtime, s.kubectl, s.slurm, s.nodeSet, s.workers,
		fmt.Sprintf("workers %v to power down by themselves", s.workers),
		func(_ context.Context, observation ephemeralPowerObservation) error {
			return ephemeralProblems(s.workers, observation.poweredDownProblem, observation.powerStateReadyProblem())
		})
	return err
}

func (s *EphemeralAutoPower) submitJob(ctx context.Context) error {
	job, err := s.submit(ctx, framework.SbatchOptions{
		JobName:   ephemeralAutoPowerJobName,
		Nodes:     len(s.workers),
		Nodelist:  s.workers,
		TimeLimit: ephemeralJobTimeLimit,
		Args:      []string{"--no-requeue"},
		Wrap:      fmt.Sprintf("sleep %.0f", ephemeralJobTimeLimit.Seconds()),
	})
	s.job = job
	return err
}

func (s *EphemeralAutoPower) waitForJobOnWorkers(ctx context.Context) error {
	observation, err := waitForEphemeralPower(ctx, s.runtime, s.kubectl, s.slurm, s.nodeSet, s.workers,
		fmt.Sprintf("workers %v to power up and run job %s", s.workers, s.job.ID),
		func(waitCtx context.Context, observation ephemeralPowerObservation) error {
			job, err := s.slurm.JobStatus(waitCtx, s.job.ID)
			if err != nil {
				return err
			}
			if !framework.IsJobAliveState(job.QueueState) {
				return &framework.PermanentError{Err: fmt.Errorf("job %s left the queue with state %q while its workers powered up",
					job.ID, job.SacctState)}
			}
			if job.QueueState != "RUNNING" {
				return fmt.Errorf("job %s has queue state %s", job.ID, job.QueueState)
			}
			return ephemeralProblems(s.workers, func(worker string) string {
				return observation.inServiceProblem(worker, s.podUIDs[worker])
			}, observation.powerStateReadyProblem())
		})
	if err != nil {
		return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, s.job, err)
	}
	for _, worker := range s.workers {
		s.podUIDs[worker] = observation.pods[worker].UID
	}
	return nil
}

func (s *EphemeralAutoPower) cancelJob(ctx context.Context) error {
	return s.slurm.CancelJob(ctx, s.job.ID, ephemeralJobTimeout)
}

func (s *EphemeralAutoPower) drainAndTargetWorker(ctx context.Context) error {
	worker := s.workers[0]
	s.drainedWorker = worker
	if _, err := s.runtime.Controller().RunWithDefaultRetry(ctx,
		slurmNodeStateCommand(worker, "DRAIN", ephemeralPowerReason)); err != nil {
		return fmt.Errorf("drain Slurm node %s: %w", worker, err)
	}
	node, err := s.slurm.NodeInfo(ctx, worker)
	if err != nil {
		return err
	}
	if !node.HasStateFlag("DRAIN") || !node.HasStateFlag("POWERED_DOWN") {
		return fmt.Errorf("Slurm node %s has state=%s after the drain, expected DRAIN+POWERED_DOWN", worker, node.State)
	}
	job, err := s.submit(ctx, framework.SbatchOptions{
		JobName:   ephemeralAutoPowerJobName + "-drained",
		Nodes:     1,
		Nodelist:  []string{worker},
		TimeLimit: ephemeralJobTimeout,
		Args:      []string{"--no-requeue"},
		Wrap:      "hostname",
	})
	s.job = job
	return err
}

func (s *EphemeralAutoPower) waitForPendingJobOnDrainedWorker(ctx context.Context) error {
	return waitForPendingJob(ctx, s.runtime, s.slurm, s.job.ID, []string{s.drainedWorker})
}

// restoreConfiguration writes back the Flux override values and waits until Slurm applies the original
// settings, so the workers do not power down again after cleanup powers them up.
func (s *EphemeralAutoPower) restoreConfiguration(ctx context.Context) error {
	if err := s.override.restore(ctx); err != nil {
		return err
	}
	if err := s.waitForNodeConfig(ctx, s.originalNodeConfig); err != nil {
		return err
	}
	return s.waitForSuspendTimes(ctx, s.originalSuspendTimes)
}

func (s *EphemeralAutoPower) waitForNodeConfig(ctx context.Context, want kubeobjects.NodeSetNodeConfig) error {
	return s.runtime.WaitFor(ctx, fmt.Sprintf("NodeSet %s nodeConfig %s", s.nodeSet.Metadata.Name, formatNodeConfig(want)),
		ephemeralConfigTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			nodeSet, err := getNodeSet(waitCtx, s.kubectl, s.nodeSet.Metadata.Namespace, s.nodeSet.Metadata.Name)
			if err != nil {
				return false, err
			}
			if problem := nodeConfigProblem(nodeSet.Spec.NodeConfig, want); problem != "" {
				return false, fmt.Errorf("NodeSet %s %s; %s", nodeSet.Metadata.Name, problem, s.nodeSetsReleaseStatus(waitCtx))
			}
			return true, nil
		})
}

func (s *EphemeralAutoPower) waitForSuspendTimes(ctx context.Context, want map[string]string) error {
	return s.runtime.WaitFor(ctx, fmt.Sprintf("Slurm to apply SuspendTime %v", want),
		ephemeralConfigTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			nodes, err := s.slurm.NodeInfosNoRetries(waitCtx, slices.Sorted(maps.Keys(want)))
			if err != nil {
				return false, err
			}
			if problem := suspendTimeProblem(nodes, want); problem != "" {
				return false, errors.New(problem)
			}
			return true, nil
		})
}

// nodeSetsReleaseStatus describes the NodeSets HelmRelease for a failure message.
func (s *EphemeralAutoPower) nodeSetsReleaseStatus(ctx context.Context) string {
	output, err := s.runtime.Kubectl().Run(ctx, "get", fluxHelmReleaseResource, fluxNodeSetsRelease,
		"-n", clusterCreationHelmNamespace, "-o", "json")
	if err != nil {
		return fmt.Sprintf("HelmRelease %s: %v", fluxNodeSetsRelease, err)
	}
	var release helmRelease
	if err := json.Unmarshal([]byte(output), &release); err != nil {
		return fmt.Sprintf("HelmRelease %s: decode: %v", fluxNodeSetsRelease, err)
	}
	ready := findMetaCondition(release.Status.Conditions, "Ready")
	if ready == nil {
		return fmt.Sprintf("HelmRelease %s has no Ready condition", fluxNodeSetsRelease)
	}
	return fmt.Sprintf("HelmRelease %s Ready=%s reason=%s message=%q", fluxNodeSetsRelease, ready.Status, ready.Reason, ready.Message)
}

func (s *EphemeralAutoPower) submit(ctx context.Context, opts framework.SbatchOptions) (framework.SbatchJob, error) {
	job, err := s.slurm.SubmitBatch(ctx, opts)
	if err != nil {
		return job, err
	}
	s.jobIDs = append(s.jobIDs, job.ID)
	return job, nil
}

// nodeConfigProblem explains how the NodeSet's power settings differ from want, or returns "".
func nodeConfigProblem(got, want kubeobjects.NodeSetNodeConfig) string {
	if !ptr.Equal(got.AutoResume, want.AutoResume) || !ptr.Equal(got.AutoSuspendSeconds, want.AutoSuspendSeconds) {
		return fmt.Sprintf("has nodeConfig %s, expected %s", formatNodeConfig(got), formatNodeConfig(want))
	}
	return ""
}

func formatNodeConfig(config kubeobjects.NodeSetNodeConfig) string {
	format := func(value any) string {
		if value == nil {
			return "unset"
		}
		return fmt.Sprint(value)
	}
	var autoResume, autoSuspendSeconds any
	if config.AutoResume != nil {
		autoResume = *config.AutoResume
	}
	if config.AutoSuspendSeconds != nil {
		autoSuspendSeconds = *config.AutoSuspendSeconds
	}
	return fmt.Sprintf("autoResume=%s autoSuspendSeconds=%s", format(autoResume), format(autoSuspendSeconds))
}

// suspendTimeProblem explains which nodes have another SuspendTime than want, or returns "".
func suspendTimeProblem(nodes []framework.SlurmNodeInfo, want map[string]string) string {
	var problems []string
	for _, node := range nodes {
		if expected, ok := want[node.Name]; ok && node.SuspendTime != expected {
			problems = append(problems, fmt.Sprintf("Slurm node %s has SuspendTime=%q, expected %q", node.Name, node.SuspendTime, expected))
		}
	}
	return strings.Join(problems, "; ")
}
