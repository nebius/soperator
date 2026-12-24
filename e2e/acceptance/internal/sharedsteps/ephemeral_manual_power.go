package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cucumber/godog"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	ephemeralManualPowerJobName = "e2e-ephemeral-manual-power"
	// ephemeralPowerUpObserveTimeout bounds the wait for a requested power up to start.
	ephemeralPowerUpObserveTimeout = 2 * time.Minute
	ephemeralPowerUpPollInterval   = 2 * time.Second
)

// EphemeralManualPower covers an administrator powering the workers of an ephemeral NodeSet without
// automatic power management down and up through Slurm.
type EphemeralManualPower struct {
	info     *framework.ClusterInfo
	runtime  framework.Runtime
	slurm    *framework.SlurmClient
	kubectl  *framework.KubectlClient
	selector *framework.WorkerSelector

	nodeSet kubeobjects.NodeSet
	workers []string
	podUIDs map[string]types.UID
	longJob framework.SbatchJob
	// pendingJob is sent to the powered down workers and runs once they are powered up.
	pendingJob framework.SbatchJob
	// cycledWorker is powered down alone and forced down while it powers up.
	cycledWorker string
	jobIDs       []string
	// changed means the scenario may have left workers powered down or marked down.
	changed bool
}

func NewEphemeralManualPower(
	info *framework.ClusterInfo,
	runtime framework.Runtime,
	slurm *framework.SlurmClient,
	kubectl *framework.KubectlClient,
	selector *framework.WorkerSelector,
) *EphemeralManualPower {
	return &EphemeralManualPower{info: info, runtime: runtime, slurm: slurm, kubectl: kubectl, selector: selector}
}

func (s *EphemeralManualPower) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^every worker of an ephemeral NodeSet without automatic power management is reserved$`, s.reserveNodeSetInScope)
	sc.Step(`^a job is running on every reserved worker$`, s.runLongJob)
	sc.Step(`^an administrator powers down the reserved workers as soon as they are free$`, s.powerDownWhenFree)
	sc.Step(`^the reserved workers are drained for the power down while the job runs$`, s.waitForDrainedWorkers)
	sc.Step(`^the job on the reserved workers is cancelled$`, s.cancelLongJob)
	sc.Step(`^the reserved workers are powered down without pods$`, s.waitForPoweredDownWorkers)
	sc.Step(`^a job sent to the powered down workers stays pending$`, s.sendPendingJob)
	sc.Step(`^an administrator marks one powered down worker as down$`, s.markWorkerDown)
	sc.Step(`^an administrator powers up the reserved workers$`, s.powerUpWorkers)
	sc.Step(`^the reserved workers return to service in new pods$`, s.waitForWorkersInNewPods)
	sc.Step(`^the pending job runs on the reserved workers$`, s.waitForPendingJob)
	sc.Step(`^an administrator powers down one reserved worker$`, s.powerDownOneWorker)
	sc.Step(`^the worker is forced down while it powers up again$`, s.forceDownWhilePoweringUp)
	sc.Step(`^that worker is powered down without a pod$`, s.waitForCycledWorkerPoweredDown)
}

func (s *EphemeralManualPower) CleanupAndReset(ctx context.Context) {
	if len(s.jobIDs) > 0 || s.changed {
		cleanupCtx, cancel := context.WithTimeout(ctx, 2*ephemeralPowerTimeout+5*time.Minute)
		defer cancel()
		err := cancelOwnedJobs(cleanupCtx, s.runtime, s.slurm, s.jobIDs)
		if s.changed {
			err = errors.Join(err, restorePoweredUpWorkers(cleanupCtx, s.runtime, s.slurm, s.workers))
		}
		if err != nil {
			err = fmt.Errorf("restore workers %v of NodeSet %s: %w", s.workers, s.nodeSet.Metadata.Name, err)
			s.runtime.Logf("cleanup: %v", err)
			framework.RecordWorkerCleanupError(ctx, err)
		}
	}
	*s = EphemeralManualPower{info: s.info, runtime: s.runtime, slurm: s.slurm, kubectl: s.kubectl, selector: s.selector}
}

// reserveNodeSetInScope opens an ownership scope for suites without one, such as the sequential suite. The
// runner releases it after cleanup.
func (s *EphemeralManualPower) reserveNodeSetInScope(ctx context.Context) (context.Context, error) {
	ctx = withDisruptiveReservation(ctx, "ephemeral manual power")
	return ctx, s.reserveNodeSet(ctx)
}

func (s *EphemeralManualPower) reserveNodeSet(ctx context.Context) error {
	nodeSets, err := listClusterNodeSets(ctx, s.kubectl, s.info.SlurmClusterName)
	if err != nil {
		return err
	}
	nodeSet, found := pickNodeSet(nodeSets, isManualPowerNodeSet)
	if !found {
		s.runtime.Logf("acceptance: no ephemeral NodeSet with autoResume false and without autoSuspendSeconds, skipping scenario")
		return godog.ErrSkip
	}
	workers := nodeSetWorkerNames(nodeSet)
	if err := s.selector.Reserve(ctx, framework.WorkerRequirements{
		NodeSet: nodeSet.Metadata.Name,
		Names:   workers,
		Count:   len(workers),
	}); err != nil {
		return err
	}
	s.nodeSet = nodeSet
	s.workers = workers

	// Reservation accepts healthy powered down workers; the scenario starts with every worker powered up.
	nodes, err := s.slurm.NodeInfosNoRetries(ctx, workers)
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
		s.runtime.Logf("Ephemeral manual power: powering up workers %v before the scenario", poweredDown)
		if err := s.runPower(ctx, powerActionUp, poweredDown...); err != nil {
			return err
		}
	}
	observation, err := s.waitFor(ctx, "every reserved worker to run in a ready pod",
		func(_ context.Context, observation ephemeralPowerObservation) error {
			return ephemeralProblems(s.workers, func(worker string) string {
				return observation.inServiceProblem(worker, "")
			}, observation.powerStateReadyProblem())
		})
	if err != nil {
		return err
	}
	s.recordPodUIDs(observation)
	s.runtime.Logf("Ephemeral manual power: reserved NodeSet %s workers %v", nodeSet.Metadata.Name, workers)
	return nil
}

func (s *EphemeralManualPower) runLongJob(ctx context.Context) error {
	job, err := s.submit(ctx, framework.SbatchOptions{
		JobName:   ephemeralManualPowerJobName,
		Nodes:     len(s.workers),
		Nodelist:  s.workers,
		TimeLimit: ephemeralJobTimeLimit,
		Args:      []string{"--no-requeue"},
		Wrap:      fmt.Sprintf("sleep %.0f", ephemeralJobTimeLimit.Seconds()),
	})
	if err != nil {
		return err
	}
	s.longJob = job
	return s.slurm.WaitForJobRunning(ctx, job.ID, ephemeralJobTimeout)
}

func (s *EphemeralManualPower) powerDownWhenFree(ctx context.Context) error {
	return s.runPower(ctx, powerActionDownASAP, s.workers...)
}

func (s *EphemeralManualPower) waitForDrainedWorkers(ctx context.Context) error {
	return s.runtime.WaitFor(ctx, fmt.Sprintf("workers %v to be drained for the power down", s.workers),
		ephemeralPowerUpObserveTimeout, framework.DefaultPollInterval/2,
		func(waitCtx context.Context) (bool, error) {
			job, err := s.slurm.JobStatus(waitCtx, s.longJob.ID)
			if err != nil {
				return false, err
			}
			if job.QueueState != "RUNNING" {
				return false, &framework.PermanentError{Err: fmt.Errorf("job %s has queue state %q after the power down request, expected RUNNING",
					job.ID, job.QueueState)}
			}
			nodes, err := s.slurm.NodeInfosNoRetries(waitCtx, s.workers)
			if err != nil {
				return false, err
			}
			for _, node := range nodes {
				if problem := drainedForPowerDownProblem(node); problem != "" {
					return false, errors.New(problem)
				}
			}
			return true, nil
		})
}

func (s *EphemeralManualPower) cancelLongJob(ctx context.Context) error {
	return s.slurm.CancelJob(ctx, s.longJob.ID, ephemeralJobTimeout)
}

func (s *EphemeralManualPower) waitForPoweredDownWorkers(ctx context.Context) error {
	return s.waitForPoweredDown(ctx, s.workers)
}

func (s *EphemeralManualPower) sendPendingJob(ctx context.Context) error {
	job, err := s.submit(ctx, framework.SbatchOptions{
		JobName:      ephemeralManualPowerJobName + "-pending",
		Nodes:        len(s.workers),
		Nodelist:     s.workers,
		TasksPerNode: 1,
		TimeLimit:    ephemeralJobTimeout,
		Args:         []string{"--no-requeue"},
		Wrap:         "srun hostname",
	})
	if err != nil {
		return err
	}
	s.pendingJob = job
	return waitForPendingJob(ctx, s.runtime, s.slurm, job.ID, s.workers)
}

func (s *EphemeralManualPower) markWorkerDown(ctx context.Context) error {
	worker := s.workers[0]
	s.changed = true
	if _, err := s.runtime.Controller().RunWithDefaultRetry(ctx,
		slurmNodeStateCommand(worker, "DOWN", ephemeralPowerReason)); err != nil {
		return fmt.Errorf("mark Slurm node %s down: %w", worker, err)
	}
	node, err := s.slurm.NodeInfo(ctx, worker)
	if err != nil {
		return err
	}
	if !node.HasStateFlag("DOWN") || !node.HasStateFlag("POWERED_DOWN") {
		return fmt.Errorf("Slurm node %s has state=%s after it was marked down, expected DOWN+POWERED_DOWN", worker, node.State)
	}
	return nil
}

func (s *EphemeralManualPower) powerUpWorkers(ctx context.Context) error {
	return s.runPower(ctx, powerActionUp, s.workers...)
}

func (s *EphemeralManualPower) waitForWorkersInNewPods(ctx context.Context) error {
	observation, err := s.waitFor(ctx, fmt.Sprintf("workers %v to return to service in new pods", s.workers),
		func(_ context.Context, observation ephemeralPowerObservation) error {
			return ephemeralProblems(s.workers, func(worker string) string {
				return observation.inServiceProblem(worker, s.podUIDs[worker])
			}, observation.powerStateReadyProblem())
		})
	if err != nil {
		return err
	}
	s.recordPodUIDs(observation)
	return nil
}

func (s *EphemeralManualPower) waitForPendingJob(ctx context.Context) error {
	return framework.WaitForJobSucceeded(ctx, s.runtime, s.slurm, s.pendingJob, ephemeralJobTimeout)
}

func (s *EphemeralManualPower) powerDownOneWorker(ctx context.Context) error {
	s.cycledWorker = s.workers[len(s.workers)-1]
	if err := s.runPower(ctx, powerActionDown, s.cycledWorker); err != nil {
		return err
	}
	return s.waitForPoweredDown(ctx, []string{s.cycledWorker})
}

func (s *EphemeralManualPower) forceDownWhilePoweringUp(ctx context.Context) error {
	worker := s.cycledWorker
	if err := s.runPower(ctx, powerActionUp, worker); err != nil {
		return err
	}
	if err := s.runtime.WaitFor(ctx, fmt.Sprintf("Slurm node %s to start powering up", worker),
		ephemeralPowerUpObserveTimeout, ephemeralPowerUpPollInterval,
		func(waitCtx context.Context) (bool, error) {
			node, err := s.slurm.NodeInfoOnce(waitCtx, worker)
			if err != nil {
				return false, err
			}
			if node.HasStateFlag("POWERING_UP") {
				return true, nil
			}
			if node.IsReadyForImmediateWork() {
				return false, &framework.PermanentError{Err: fmt.Errorf("Slurm node %s powered up before it was seen powering up: state=%s",
					worker, node.State)}
			}
			return false, fmt.Errorf("Slurm node %s has state=%s", worker, node.State)
		}); err != nil {
		return err
	}
	return s.runPower(ctx, powerActionDownForce, worker)
}

func (s *EphemeralManualPower) waitForCycledWorkerPoweredDown(ctx context.Context) error {
	return s.waitForPoweredDown(ctx, []string{s.cycledWorker})
}

func (s *EphemeralManualPower) waitForPoweredDown(ctx context.Context, workers []string) error {
	_, err := s.waitFor(ctx, fmt.Sprintf("workers %v to be powered down without pods", workers),
		func(waitCtx context.Context, observation ephemeralPowerObservation) error {
			if err := ephemeralProblems(workers, observation.poweredDownProblem, observation.powerStateReadyProblem()); err != nil {
				return err
			}
			return s.checkClaims(waitCtx, workers)
		})
	return err
}

// checkClaims checks that the node-local disks of powered down workers follow the PVC retention policy of their
// StatefulSet: Soperator deletes them unless the NodeSet retains them.
func (s *EphemeralManualPower) checkClaims(ctx context.Context, workers []string) error {
	var sts kubeobjects.KruiseStatefulSet
	if err := s.kubectl.GetJSON(ctx, &sts, "get", kruiseStatefulSetResource, s.nodeSet.Metadata.Name,
		"-n", s.nodeSet.Metadata.Namespace, "-o", "json"); err != nil {
		return fmt.Errorf("get worker StatefulSet %s: %w", s.nodeSet.Metadata.Name, err)
	}
	names := workerClaimNames(sts, workers)
	if len(names) == 0 {
		return nil
	}
	existing, err := s.existingClaims(ctx, names)
	if err != nil {
		return err
	}
	return claimRetentionProblem(sts, names, existing)
}

func (s *EphemeralManualPower) existingClaims(ctx context.Context, names []string) (map[string]bool, error) {
	args := append([]string{"get", "persistentvolumeclaims"}, names...)
	args = append(args, "-n", s.nodeSet.Metadata.Namespace, "--ignore-not-found", "-o", "json")
	output, err := s.runtime.Kubectl().RunWithDefaultRetry(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("get PVCs %v: %w", names, err)
	}
	existing := make(map[string]bool, len(names))
	if strings.TrimSpace(output) == "" {
		return existing, nil
	}
	// kubectl prints one named object as itself and several as a List.
	var response struct {
		corev1.PersistentVolumeClaim
		Items []corev1.PersistentVolumeClaim `json:"items"`
	}
	if err := json.Unmarshal([]byte(output), &response); err != nil {
		return nil, fmt.Errorf("decode PVCs %v: %w", names, err)
	}
	if response.Name != "" {
		response.Items = append(response.Items, response.PersistentVolumeClaim)
	}
	for _, claim := range response.Items {
		existing[claim.Name] = claim.DeletionTimestamp == nil
	}
	return existing, nil
}

func (s *EphemeralManualPower) waitFor(
	ctx context.Context,
	description string,
	check func(context.Context, ephemeralPowerObservation) error,
) (ephemeralPowerObservation, error) {
	return waitForEphemeralPower(ctx, s.runtime, s.kubectl, s.slurm, s.nodeSet, s.workers, description, check)
}

func (s *EphemeralManualPower) runPower(ctx context.Context, action string, workers ...string) error {
	s.changed = true
	// Slurm treats a repeated power request for a node in the requested transition as a no-op.
	if _, err := s.runtime.Controller().RunWithDefaultRetry(ctx, slurmPowerCommand(action, workers...)); err != nil {
		return fmt.Errorf("power %s workers %v: %w", action, workers, err)
	}
	return nil
}

func (s *EphemeralManualPower) submit(ctx context.Context, opts framework.SbatchOptions) (framework.SbatchJob, error) {
	job, err := s.slurm.SubmitBatch(ctx, opts)
	if err != nil {
		return job, err
	}
	s.jobIDs = append(s.jobIDs, job.ID)
	return job, nil
}

func (s *EphemeralManualPower) recordPodUIDs(observation ephemeralPowerObservation) {
	s.podUIDs = make(map[string]types.UID, len(s.workers))
	for _, worker := range s.workers {
		s.podUIDs[worker] = observation.pods[worker].UID
	}
}

// drainedForPowerDownProblem explains why a busy node is not waiting for its jobs to power down, or returns "".
func drainedForPowerDownProblem(node framework.SlurmNodeInfo) string {
	busy := node.HasStateFlag("ALLOCATED") || node.HasStateFlag("MIXED")
	if !busy || !node.HasStateFlag("DRAIN") || !node.HasStateFlag("POWER_DOWN") ||
		node.HasStateFlag("POWERING_DOWN") || node.HasStateFlag("POWERED_DOWN") {
		return fmt.Sprintf("Slurm node %s has state=%s reason=%q, expected a busy node with DRAIN+POWER_DOWN",
			node.Name, node.State, node.Reason)
	}
	return ""
}

// workerClaimNames lists the PVCs of the workers' volume claim templates.
func workerClaimNames(sts kubeobjects.KruiseStatefulSet, workers []string) []string {
	var names []string
	for _, worker := range workers {
		for _, template := range sts.Spec.VolumeClaimTemplates {
			names = append(names, template.Metadata.Name+"-"+worker)
		}
	}
	return names
}

// claimRetentionProblem checks the PVCs of powered down workers against the StatefulSet's whenScaled policy.
// Kruise defaults an unset policy to Retain. existing maps a PVC that is not being deleted to true.
func claimRetentionProblem(sts kubeobjects.KruiseStatefulSet, names []string, existing map[string]bool) error {
	retain := sts.Spec.PersistentVolumeClaimRetentionPolicy == nil ||
		!strings.EqualFold(sts.Spec.PersistentVolumeClaimRetentionPolicy.WhenScaled, "Delete")
	var problems []string
	for _, name := range names {
		present, found := existing[name]
		switch {
		case retain && !present:
			problems = append(problems, fmt.Sprintf("PVC %s is missing or being deleted, expected whenScaled Retain to keep it", name))
		case !retain && found:
			problems = append(problems, fmt.Sprintf("PVC %s still exists, expected whenScaled Delete to delete it", name))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; "))
}
