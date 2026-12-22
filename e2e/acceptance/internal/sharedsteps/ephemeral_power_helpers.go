package sharedsteps

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	// ephemeralPowerTimeout bounds one power change: SuspendTimeout, or a pod start and slurmd registration.
	ephemeralPowerTimeout = 15 * time.Minute
	// ephemeralPendingWindow is how long a job must stay pending to prove that Slurm does not power its
	// workers up.
	ephemeralPendingWindow = time.Minute
	ephemeralPendingMargin = 2 * time.Minute
	ephemeralJobTimeLimit  = time.Hour
	ephemeralJobTimeout    = 10 * time.Minute
	// ephemeralPowerReason marks Slurm node states that the ephemeral power scenarios set, so cleanup resumes
	// only those.
	ephemeralPowerReason = "e2e-ephemeral-power"
)

// ephemeralPowerObservation is one read of the workers of an ephemeral NodeSet in Slurm, in Kubernetes and in
// its NodeSetPowerState.
type ephemeralPowerObservation struct {
	nodeSet    kubeobjects.NodeSet
	powerState kubeobjects.NodeSetPowerState
	nodes      map[string]framework.SlurmNodeInfo
	pods       map[string]corev1.Pod
}

func observeEphemeralPower(
	ctx context.Context,
	kubectl *framework.KubectlClient,
	slurm *framework.SlurmClient,
	nodeSet kubeobjects.NodeSet,
	workers []string,
) (ephemeralPowerObservation, error) {
	var observation ephemeralPowerObservation
	current, err := getNodeSet(ctx, kubectl, nodeSet.Metadata.Namespace, nodeSet.Metadata.Name)
	if err != nil {
		return observation, err
	}
	if err := kubectl.GetJSON(ctx, &observation.powerState, "get", "nodesetpowerstate", nodeSet.Metadata.Name,
		"-n", nodeSet.Metadata.Namespace, "-o", "json"); err != nil {
		return observation, fmt.Errorf("get NodeSetPowerState %s: %w", nodeSet.Metadata.Name, err)
	}
	nodes, err := slurm.NodeInfosNoRetries(ctx, workers)
	if err != nil {
		return observation, err
	}
	pods, err := nodeSetPodsBySlurmNode(ctx, kubectl, current)
	if err != nil {
		return observation, err
	}
	observation.nodeSet = current
	observation.pods = pods
	observation.nodes = make(map[string]framework.SlurmNodeInfo, len(nodes))
	for _, node := range nodes {
		observation.nodes[node.Name] = node
	}
	return observation, nil
}

// active reports whether NodeSetPowerState asks for the worker to be powered up.
func (o ephemeralPowerObservation) active(worker string) bool {
	return slices.ContainsFunc(o.powerState.Spec.ActiveNodes, func(ordinal int32) bool {
		return fmt.Sprintf("%s-%d", o.nodeSet.Metadata.Name, ordinal) == worker
	})
}

// poweredDownProblem explains why the worker is not cleanly powered down without a pod, or returns "".
func (o ephemeralPowerObservation) poweredDownProblem(worker string) string {
	node, found := o.nodes[worker]
	switch {
	case !found:
		return fmt.Sprintf("Slurm node %s is missing", worker)
	case !isCleanlyPoweredDown(node):
		return fmt.Sprintf("Slurm node %s has state=%s reason=%q, expected IDLE+POWERED_DOWN", worker, node.State, node.Reason)
	case o.active(worker):
		return fmt.Sprintf("%s is active in NodeSetPowerState %s: %v", worker, o.powerState.Metadata.Name, o.powerState.Spec.ActiveNodes)
	}
	if pod, found := o.pods[worker]; found {
		return fmt.Sprintf("worker %s still has pod %s (UID %s, phase %s, terminating %t)",
			worker, pod.Name, pod.UID, pod.Status.Phase, pod.DeletionTimestamp != nil)
	}
	return ""
}

// inServiceProblem explains why the worker does not run in a ready pod with a registered slurmd, or returns "".
// A non-empty previousPodUID also requires a new pod.
func (o ephemeralPowerObservation) inServiceProblem(worker string, previousPodUID types.UID) string {
	node, found := o.nodes[worker]
	switch {
	case !found:
		return fmt.Sprintf("Slurm node %s is missing", worker)
	case !node.IsReadyForImmediateWork():
		return fmt.Sprintf("Slurm node %s has state=%s reason=%q, expected a powered-up healthy node", worker, node.State, node.Reason)
	case !o.active(worker):
		return fmt.Sprintf("%s is not active in NodeSetPowerState %s: %v", worker, o.powerState.Metadata.Name, o.powerState.Spec.ActiveNodes)
	}
	pod, found := o.pods[worker]
	switch {
	case !found:
		return fmt.Sprintf("worker %s has no pod", worker)
	case pod.DeletionTimestamp != nil || !kubeobjects.PodReady(pod):
		return fmt.Sprintf("pod %s of worker %s is not ready (phase %s, terminating %t)",
			pod.Name, worker, pod.Status.Phase, pod.DeletionTimestamp != nil)
	case previousPodUID != "" && pod.UID == previousPodUID:
		return fmt.Sprintf("pod %s of worker %s still has the UID %s it had before the power down", pod.Name, worker, pod.UID)
	}
	return ""
}

// powerStateReadyProblem explains why the NodeSet does not report the current NodeSetPowerState as applied, or
// returns "".
func (o ephemeralPowerObservation) powerStateReadyProblem() string {
	name := o.nodeSet.Metadata.Name
	condition := findMetaCondition(o.nodeSet.Status.Conditions, "PowerStateReady")
	if condition == nil {
		return fmt.Sprintf("NodeSet %s has no PowerStateReady condition", name)
	}
	if condition.Status != metav1.ConditionTrue || condition.ObservedGeneration != o.nodeSet.Metadata.Generation {
		return fmt.Sprintf("NodeSet %s generation %d has PowerStateReady=%s for generation %d: %s: %s",
			name, o.nodeSet.Metadata.Generation, condition.Status, condition.ObservedGeneration, condition.Reason, condition.Message)
	}
	if applied := o.nodeSet.Status.AppliedPowerState; applied == nil || applied.Generation != o.powerState.Metadata.Generation {
		var appliedGeneration int64
		if applied != nil {
			appliedGeneration = applied.Generation
		}
		return fmt.Sprintf("NodeSet %s applied NodeSetPowerState generation %d, current generation %d",
			name, appliedGeneration, o.powerState.Metadata.Generation)
	}
	return ""
}

// ephemeralProblems joins the problems of every worker and of the NodeSet power state.
func ephemeralProblems(workers []string, workerProblem func(string) string, nodeSetProblem string) error {
	var problems []string
	for _, worker := range workers {
		if problem := workerProblem(worker); problem != "" {
			problems = append(problems, problem)
		}
	}
	if nodeSetProblem != "" {
		problems = append(problems, nodeSetProblem)
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; "))
}

// pendingJobProblem explains why the job does not wait for powered down workers that Slurm leaves powered down,
// or returns "".
func pendingJobProblem(job framework.SlurmJobInfo, nodes []framework.SlurmNodeInfo) string {
	if job.QueueState != "PENDING" {
		return fmt.Sprintf("job %s has queue state %q, expected PENDING", job.ID, job.QueueState)
	}
	for _, node := range nodes {
		if !node.HasStateFlag("POWERED_DOWN") || node.HasStateFlag("POWERING_UP") {
			return fmt.Sprintf("Slurm node %s has state=%s while job %s is pending, expected it to stay POWERED_DOWN",
				node.Name, node.State, job.ID)
		}
	}
	return ""
}

// waitForPendingJob proves that the job stays pending for ephemeralPendingWindow while its workers stay powered
// down.
func waitForPendingJob(ctx context.Context, runtime framework.Runtime, slurm *framework.SlurmClient, jobID string, workers []string) error {
	start := time.Now()
	return runtime.WaitFor(ctx, fmt.Sprintf("job %s to stay pending on powered down workers %v", jobID, workers),
		// The margin covers a slow poll whose reads retry after the window has passed.
		ephemeralPendingWindow+ephemeralPendingMargin, framework.DefaultPollInterval/2,
		func(waitCtx context.Context) (bool, error) {
			job, err := slurm.JobStatus(waitCtx, jobID)
			if err != nil {
				return false, err
			}
			nodes, err := slurm.NodeInfosNoRetries(waitCtx, workers)
			if err != nil {
				return false, err
			}
			if problem := pendingJobProblem(job, nodes); problem != "" {
				return false, &framework.PermanentError{Err: errors.New(problem)}
			}
			return time.Since(start) >= ephemeralPendingWindow, nil
		})
}

// restorePoweredUpWorkers returns workers left powered down or marked by a scenario to service. A worker that
// someone else drained or marked down is left as it is and reported, so cleanup does not hide its fault.
func restorePoweredUpWorkers(ctx context.Context, runtime framework.Runtime, slurm *framework.SlurmClient, workers []string) error {
	var nodes []framework.SlurmNodeInfo
	// Slurm ignores a power up of a node that is still powering down.
	if err := runtime.WaitFor(ctx, fmt.Sprintf("workers %v to finish powering down", workers),
		ephemeralPowerTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			var err error
			if nodes, err = slurm.NodeInfosNoRetries(waitCtx, workers); err != nil {
				return false, err
			}
			return !slices.ContainsFunc(nodes, isPowerDownInProgress), nil
		}); err != nil {
		return err
	}

	var restored, poweredDown, faults []string
	for _, node := range nodes {
		if isFaultedOutsideScenario(node) {
			faults = append(faults, fmt.Sprintf("Slurm node %s has state=%s reason=%q set outside the scenario", node.Name, node.State, node.Reason))
			continue
		}
		restored = append(restored, node.Name)
		if resumable := node.HasStateFlag("DRAIN") || node.HasStateFlag("DOWN") && !node.HasStateFlag("POWERED_DOWN"); resumable && setByScenario(node) {
			if _, err := runtime.Controller().RunWithDefaultRetry(ctx, slurmNodeStateCommand(node.Name, "RESUME", "")); err != nil {
				return fmt.Errorf("resume Slurm node %s: %w", node.Name, err)
			}
		}
		// A worker that the scenario marked down returns to service once it powers up and registers again.
		if node.HasStateFlag("POWERED_DOWN") {
			poweredDown = append(poweredDown, node.Name)
		}
	}
	if len(poweredDown) > 0 {
		runtime.Logf("cleanup: powering up workers %v", poweredDown)
		if _, err := runtime.Controller().RunWithDefaultRetry(ctx, slurmPowerCommand(powerActionUp, poweredDown...)); err != nil {
			return fmt.Errorf("power up workers %v: %w", poweredDown, err)
		}
	}

	if len(restored) > 0 {
		if err := runtime.WaitFor(ctx, fmt.Sprintf("workers %v to return to service", restored),
			ephemeralPowerTimeout, framework.DefaultPollInterval,
			func(waitCtx context.Context) (bool, error) {
				nodes, err := slurm.NodeInfosNoRetries(waitCtx, restored)
				if err != nil {
					return false, err
				}
				for _, node := range nodes {
					if !node.IsReadyForImmediateWork() {
						return false, fmt.Errorf("Slurm node %s has state=%s reason=%q", node.Name, node.State, node.Reason)
					}
				}
				return true, nil
			}); err != nil {
			return err
		}
	}
	if len(faults) > 0 {
		return errors.New(strings.Join(faults, "; "))
	}
	return nil
}

// isFaultedOutsideScenario reports a worker drained, down or failed for a reason that the ephemeral power
// scenarios did not set.
func isFaultedOutsideScenario(node framework.SlurmNodeInfo) bool {
	faulted := node.HasStateFlag("DRAIN") || node.HasStateFlag("DOWN") || node.HasStateFlag("FAIL")
	return faulted && !setByScenario(node)
}

// setByScenario reports a node reason that the ephemeral power scenarios set, including Slurm's own drain for
// `scontrol power down asap`.
func setByScenario(node framework.SlurmNodeInfo) bool {
	return node.ReasonContains(ephemeralPowerReason) || node.ReasonContains(powerDownASAPReason)
}

// cancelOwnedJobs cancels jobs a scenario submitted and keeps going after a failure.
func cancelOwnedJobs(ctx context.Context, runtime framework.Runtime, slurm *framework.SlurmClient, jobIDs []string) error {
	var errs []error
	for _, id := range jobIDs {
		if err := slurm.CancelJob(ctx, id, 2*time.Minute); err != nil {
			runtime.Logf("cleanup: cancel job %s: %v", id, err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// waitForEphemeralPower polls the NodeSet's workers until check accepts an observation.
func waitForEphemeralPower(
	ctx context.Context,
	runtime framework.Runtime,
	kubectl *framework.KubectlClient,
	slurm *framework.SlurmClient,
	nodeSet kubeobjects.NodeSet,
	workers []string,
	description string,
	check func(context.Context, ephemeralPowerObservation) error,
) (ephemeralPowerObservation, error) {
	var observation ephemeralPowerObservation
	err := runtime.WaitFor(ctx, description, ephemeralPowerTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			current, err := observeEphemeralPower(waitCtx, kubectl, slurm, nodeSet, workers)
			if err != nil {
				return false, err
			}
			if err := check(waitCtx, current); err != nil {
				return false, err
			}
			observation = current
			return true, nil
		})
	return observation, err
}
