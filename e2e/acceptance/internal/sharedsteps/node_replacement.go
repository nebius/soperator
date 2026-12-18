package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/cucumber/godog"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const (
	nodeReplacementEnabledFlag          = "--enable-node-replacement"
	nodeReplacementMaintenanceCondition = "NebiusComputeMaintenanceScheduled"
	// The reason field of a real condition carries the maintenance event ID; this fake ID marks the
	// condition as owned by the test. Mk8s clears the condition only for its own maintenance events.
	nodeReplacementMaintenanceReason = "AcceptanceTest"
	// Mk8s parses the message as JSON and ignores a condition without nvlInstanceGroupID,
	// so the test event does not trigger rack maintenance remediation.
	nodeReplacementMaintenanceMessage = `{"reason":"acceptance test"}`
	nodeReplacementDrainReason        = "[compute_maintenance] node replacement process"

	// soperatorchecks replaces the node for any check that drains with a reason with this prefix.
	nodeReplacementHealthCheckReason = "[node_problem]"
	// healthCheckInjectErrorReasonPart is the health-checker check name reported for --inject-error,
	// see docs/passive-checks.md. It separates the simulated failure from a real [node_problem] drain.
	healthCheckInjectErrorReasonPart = "inject_error"

	// gpu_health_check passes --inject-error to the health-checker while this node-local marker exists,
	// so only the Soperator run of the health-checker fails and nothing reaches platform monitoring of the host.
	healthCheckInjectErrorMarker     = "/opt/soperator-outputs/local/health_checker_inject_error"
	healthCheckInjectErrorResolution = "RedeployProfile"

	// The Mk8s remediation controller records this event on a node right before it marks the
	// machine for replacement, and only while the node still exists. A node deleted by Soperator
	// never gets it, so the event proves that the platform performed the replacement.
	platformNodeDeletingEventReason = "NodeDeleting"

	// These timeouts intentionally leave slack for slower replacement flows; tune
	// them together with the CI step budget when this scenario evolves. Compute
	// has been observed to drop a deleted Kubernetes node's instance more than
	// 20 minutes after the replacement node was already serving the worker.
	nodeReplacementJobTimeout    = 5 * time.Minute
	nodeReplacementDrainTimeout  = 10 * time.Minute
	nodeReplacementRemoveTimeout = 30 * time.Minute
	nodeReplacementReadyTimeout  = 20 * time.Minute
	nodeReplacementJobHold       = 30 * time.Minute
)

type NodeReplacement struct {
	runtime              framework.Runtime
	slurm                *framework.SlurmClient
	kubectl              *framework.KubectlClient
	selector             *framework.WorkerSelector
	replacementWorker    framework.WorkerInfo
	original             framework.WorkerReplacementSnapshot
	maintenanceJob       framework.SbatchJob
	maintenanceRequested bool
	maintenanceRecovery  bool
	faultInjected        bool
}

func NewNodeReplacement(runtime framework.Runtime, slurm *framework.SlurmClient, selector *framework.WorkerSelector) *NodeReplacement {
	return &NodeReplacement{
		runtime:  runtime,
		slurm:    slurm,
		kubectl:  framework.NewKubectlClient(runtime),
		selector: selector,
	}
}

func (s *NodeReplacement) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^health-check-driven node replacement is enabled$`, s.healthCheckDrivenNodeReplacementIsEnabled)
	sc.Step(`^a test job is submitted and running on a (CPU|GPU) worker node$`, func(ctx context.Context, kind string) (context.Context, error) {
		ctx = withDisruptiveReservation(ctx, "node replacement")
		return ctx, s.aTestJobIsSubmittedAndRunningOnWorkerNode(ctx, kind)
	})
	sc.Step(`^a test job is submitted and running on an idle GPU worker node$`, func(ctx context.Context) (context.Context, error) {
		ctx = withDisruptiveReservation(ctx, "health-check replacement")
		return ctx, s.aTestJobIsSubmittedAndRunningOnAnIdleGPUWorkerNode(ctx)
	})
	sc.Step(`^a maintenance event is triggered for that node$`, s.aMaintenanceEventIsTriggeredForThatNode)
	sc.Step(`^the node is drained with a maintenance reason$`, s.theNodeIsDrainedWithAMaintenanceReason)
	sc.Step(`^a GPU health check failure is simulated on that node$`, s.aGPUHealthCheckFailureIsSimulatedOnThatNode)
	sc.Step(`^the node is drained with a node problem reason$`, s.theNodeIsDrainedWithANodeProblemReason)
	sc.Step(`^the node is draining with a node problem reason while the test job is running$`, s.theNodeIsDrainingWithANodeProblemReasonWhileTheTestJobIsRunning)
	sc.Step(`^a maintenance event is triggered while that node is draining$`, s.aMaintenanceEventIsTriggeredWhileThatNodeIsDraining)
	sc.Step(`^the node remains drained while the test job is running$`, s.theNodeRemainsDrainedWhileTheTestJobIsRunning)
	sc.Step(`^a maintenance event is triggered after that node has fully drained$`, s.aMaintenanceEventIsTriggeredAfterThatNodeHasFullyDrained)
	sc.Step(`^the test job is cancelled$`, s.theTestJobIsCancelled)
	sc.Step(`^the old instance is removed$`, s.theOldInstanceIsRemoved)
	sc.Step(`^the platform reported deleting the old node$`, s.thePlatformReportedDeletingTheOldNode)
	sc.Step(`^a replacement node joins the cluster$`, s.aReplacementNodeJoinsTheCluster)
	sc.Step(`^the replacement node passes GPU validation$`, s.theReplacementNodePassesGPUValidation)
	sc.Step(`^the replacement CPU worker is operational$`, s.theReplacementCPUWorkerIsOperational)
}

func (s *NodeReplacement) healthCheckDrivenNodeReplacementIsEnabled(ctx context.Context) error {
	var deployments appsv1.DeploymentList
	if err := s.kubectl.GetJSON(ctx, &deployments, "get", "deployments", "-n", framework.SoperatorSystemNamespace,
		"-l", "control-plane=soperatorchecks", "-o", "json"); err != nil {
		return fmt.Errorf("read health-check replacement configuration: %w", err)
	}
	if len(deployments.Items) == 0 {
		s.runtime.Logf("Skipping health-check-driven node replacement: soperatorchecks is not deployed")
		return godog.ErrSkip
	}
	if len(deployments.Items) != 1 {
		return fmt.Errorf("read health-check replacement configuration: expected one soperatorchecks Deployment in %s, found %d",
			framework.SoperatorSystemNamespace, len(deployments.Items))
	}
	deployment := deployments.Items[0]
	for _, container := range deployment.Spec.Template.Spec.Containers {
		if container.Name != "manager" {
			continue
		}
		if slices.Contains(container.Args, nodeReplacementEnabledFlag+"=false") {
			s.runtime.Logf("Skipping health-check-driven node replacement: %s=false in Deployment %s/%s", nodeReplacementEnabledFlag, deployment.Namespace, deployment.Name)
			return godog.ErrSkip
		}
		return nil
	}
	return fmt.Errorf("read health-check replacement configuration: manager container is missing from Deployment %s/%s", deployment.Namespace, deployment.Name)
}

func (s *NodeReplacement) CleanupAndReset(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nodeReplacementRemoveTimeout+nodeReplacementReadyTimeout+time.Minute)
	defer cancel()
	if s.maintenanceRecovery && s.faultInjected {
		if err := s.ensureMaintenanceForCleanup(cleanupCtx); err != nil {
			s.runtime.Logf("Cleanup: request maintenance before cancelling job %s on worker %s: %v", s.maintenanceJob.ID, s.original.WorkerName, err)
		}
	}
	if !s.maintenanceJob.IsZero() {
		if cancelErr := s.cancelJob(cleanupCtx, s.maintenanceJob.ID); cancelErr != nil {
			s.runtime.Logf("Cleanup: cancel maintenance job: %v", cancelErr)
		}
	}
	if s.maintenanceRequested || s.faultInjected {
		// Recovery can depend on a held job whose submission response was lost.
		if err := framework.DrainWorkerReservation(ctx); err != nil {
			reportCleanupErrorf(ctx, s.runtime, "drain replacement jobs for %s: %w", s.original.WorkerName, err)
		}
	}
	// Give restoration its full budget after job draining.
	recoveryCtx, recoveryCancel := context.WithTimeout(ctx, nodeReplacementRemoveTimeout+nodeReplacementReadyTimeout)
	defer recoveryCancel()
	if s.maintenanceRequested {
		if err := s.finishMaintenance(recoveryCtx); err != nil {
			reportCleanupErrorf(ctx, s.runtime, "finish maintenance for worker %s, original host %s/%s, instance %s: %v",
				s.original.WorkerName, s.original.NodeName, s.original.NodeUID, s.original.InstanceID, err)
		}
	}
	if s.faultInjected {
		if err := s.finishHealthCheckReplacement(recoveryCtx); err != nil {
			reportCleanupErrorf(ctx, s.runtime, "finish health check replacement for worker %s, original host %s/%s, instance %s: %v",
				s.original.WorkerName, s.original.NodeName, s.original.NodeUID, s.original.InstanceID, err)
		}
	}
	s.replacementWorker = framework.WorkerInfo{}
	s.original = framework.WorkerReplacementSnapshot{}
	s.maintenanceJob = framework.SbatchJob{}
	s.maintenanceRequested = false
	s.maintenanceRecovery = false
	s.faultInjected = false
}

func (s *NodeReplacement) aTestJobIsSubmittedAndRunningOnWorkerNode(ctx context.Context, workerType string) error {
	workers, err := s.selector.Acquire(ctx, framework.WorkerRequirements{Kind: workerType, Count: 1, Idle: true})
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	return s.submitTestJobOnWorker(ctx, workers[0])
}

func (s *NodeReplacement) aTestJobIsSubmittedAndRunningOnAnIdleGPUWorkerNode(ctx context.Context) error {
	s.maintenanceRecovery = true
	workers, err := s.selector.Acquire(ctx, framework.WorkerRequirements{Kind: "GPU", Count: 1, Idle: true})
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	return s.submitTestJobOnWorker(ctx, workers[0])
}

func (s *NodeReplacement) submitTestJobOnWorker(ctx context.Context, worker framework.WorkerInfo) error {
	if err := s.selectWorker(ctx, worker); err != nil {
		return err
	}
	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName:   "e2e-node-replacement",
		Nodelist:  []string{s.replacementWorker.Name},
		TimeLimit: nodeReplacementJobHold + nodeReplacementJobTimeout,
		Wrap:      fmt.Sprintf("sleep %.0f", nodeReplacementJobHold.Seconds()),
	})
	if err != nil {
		return err
	}
	s.maintenanceJob = job
	s.runtime.Logf("Node replacement: submitted maintenance job id=%s stdout=%s stderr=%s",
		job.ID, job.StdoutPath, job.StderrPath)

	return s.slurm.WaitForJobRunning(ctx, job.ID, nodeReplacementJobTimeout)
}

func (s *NodeReplacement) selectWorker(ctx context.Context, worker framework.WorkerInfo) error {
	original, err := framework.CaptureWorkerReplacement(ctx, s.runtime, s.kubectl, s.slurm, worker.Name)
	if err != nil {
		return fmt.Errorf("record original worker for replacement: %w", err)
	}
	s.replacementWorker = worker
	s.original = original
	return nil
}

func (s *NodeReplacement) aMaintenanceEventIsTriggeredForThatNode(ctx context.Context) error {
	if err := framework.RequireReservedHost(ctx, s.kubectl, s.original.NodeName); err != nil {
		return err
	}
	// Keep ownership even if the patch succeeds but its response is lost.
	s.maintenanceRequested = true
	return triggerNodeMaintenance(ctx, s.runtime, s.original.NodeName)
}

func triggerNodeMaintenance(ctx context.Context, runtime framework.Runtime, nodeName string) error {
	condition := corev1.NodeCondition{
		Type:               corev1.NodeConditionType(nodeReplacementMaintenanceCondition),
		Status:             corev1.ConditionTrue,
		Reason:             nodeReplacementMaintenanceReason,
		Message:            nodeReplacementMaintenanceMessage,
		LastTransitionTime: metav1.NewTime(time.Now().UTC()),
	}
	patch, err := json.Marshal(map[string]any{"status": map[string]any{"conditions": []corev1.NodeCondition{condition}}})
	if err != nil {
		return fmt.Errorf("encode maintenance condition: %w", err)
	}
	if _, err := runtime.Kubectl().Run(ctx, "patch", "node", nodeName,
		"--subresource=status", "--type=strategic", "-p", string(patch)); err != nil {
		return fmt.Errorf("patch maintenance condition: %w", err)
	}
	return nil
}

func maintenanceReasonMatches(reason string) bool {
	return strings.HasPrefix(strings.TrimSpace(reason), "[compute_maintenance]")
}

func (s *NodeReplacement) theNodeIsDrainedWithAMaintenanceReason(ctx context.Context) error {
	return s.waitForMaintenanceDrain(ctx, nil)
}

func (s *NodeReplacement) waitForMaintenanceDrain(ctx context.Context, guard func(context.Context) error) error {
	workerName := s.replacementWorker.Name
	return s.runtime.WaitFor(ctx, "node drain reason", nodeReplacementDrainTimeout, 15*time.Second, func(waitCtx context.Context) (bool, error) {
		if guard != nil {
			if err := guard(waitCtx); err != nil {
				return false, err
			}
		}
		node, err := s.slurm.NodeInfo(waitCtx, workerName)
		if err != nil {
			return false, err
		}
		if !node.HasStateFlag("DRAIN") || !maintenanceReasonMatches(node.Reason) {
			return false, fmt.Errorf("worker %s maintenance drain pending: state=%s reason=%q instance=%s",
				workerName, node.State, node.Reason, node.InstanceID)
		}
		return true, nil
	})
}

func (s *NodeReplacement) theTestJobIsCancelled(ctx context.Context) error {
	if err := s.cancelJob(ctx, s.maintenanceJob.ID); err != nil {
		return err
	}
	return nil
}

func (s *NodeReplacement) theOldInstanceIsRemoved(ctx context.Context) error {
	return framework.WaitForInstanceRemoval(ctx, s.runtime, s.original.InstanceID, nodeReplacementRemoveTimeout, 30*time.Second)
}

// Runs after the old instance is gone, so the event is either already recorded or never will be.
func (s *NodeReplacement) thePlatformReportedDeletingTheOldNode(ctx context.Context) error {
	if s.original.NodeName == "" || s.original.NodeUID == "" {
		return fmt.Errorf("original node is not captured")
	}
	events, err := s.kubectl.NodeEvents(ctx, s.original.NodeName, s.original.NodeUID)
	if err != nil {
		return err
	}
	if hasEventReason(events, platformNodeDeletingEventReason) {
		return nil
	}
	return fmt.Errorf("the platform did not report deleting node %s (UID %s): expected an event with reason %s, observed events: %s",
		s.original.NodeName, s.original.NodeUID, platformNodeDeletingEventReason, describeEvents(events))
}

func hasEventReason(events []corev1.Event, reason string) bool {
	for _, event := range events {
		if event.Reason == reason {
			return true
		}
	}
	return false
}

func describeEvents(events []corev1.Event) string {
	if len(events) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(events))
	for _, event := range events {
		parts = append(parts, fmt.Sprintf("%s/%s from %s: %s", event.Type, event.Reason, event.Source.Component, event.Message))
	}
	return strings.Join(parts, "; ")
}

func (s *NodeReplacement) aReplacementNodeJoinsTheCluster(ctx context.Context) error {
	return s.waitForReplacement(ctx, nodeReplacementReadyTimeout, nil)
}

func (s *NodeReplacement) waitForReplacement(ctx context.Context, timeout time.Duration, guard func(context.Context) error) error {
	return s.runtime.WaitFor(ctx, "replacement worker ready on a new host", timeout, 60*time.Second, func(waitCtx context.Context) (bool, error) {
		if guard != nil {
			if err := guard(waitCtx); err != nil {
				return false, err
			}
		}
		pod, ready, err := framework.ObserveWorkerReplacement(waitCtx, s.runtime, s.kubectl, s.slurm, s.original)
		if err != nil || ready {
			return ready, err
		}
		return false, fmt.Errorf("worker %s replacement pending: original host=%s UID=%s instance=%s pod UID=%s host=%s",
			s.original.WorkerName, s.original.NodeName, s.original.NodeUID, s.original.InstanceID, pod.UID, pod.Spec.NodeName)
	})
}

// An owned maintenance event must finish; clearing it midway would leave a
// drained or cordoned host behind. A rejected patch owns no condition to finish.
func (s *NodeReplacement) finishMaintenance(ctx context.Context) error {
	host, present, err := s.kubectl.NodeIfPresent(ctx, s.original.NodeName)
	if err != nil {
		return fmt.Errorf("inspect original maintenance host: %w", err)
	}
	if present && host.UID == s.original.NodeUID && !nodeMaintenanceEventOwned(host) {
		return nil
	}
	return s.waitForReplacement(ctx, nodeReplacementRemoveTimeout+nodeReplacementReadyTimeout, nil)
}

func nodeMaintenanceEventOwned(host corev1.Node) bool {
	for _, condition := range host.Status.Conditions {
		if condition.Type == corev1.NodeConditionType(nodeReplacementMaintenanceCondition) &&
			condition.Status == corev1.ConditionTrue && condition.Reason == nodeReplacementMaintenanceReason {
			return true
		}
	}
	return false
}

func (s *NodeReplacement) aGPUHealthCheckFailureIsSimulatedOnThatNode(ctx context.Context) error {
	if s.replacementWorker.Name == "" {
		return fmt.Errorf("worker is not selected")
	}
	if err := framework.RequireReservedHost(ctx, s.kubectl, s.original.NodeName); err != nil {
		return err
	}
	// Mark before running: cleanup must inspect the node even when the command ran
	// but its result never came back.
	s.faultInjected = true
	if _, err := s.runtime.Worker(s.replacementWorker).RunWithDefaultRetry(ctx, healthCheckInjectErrorCommand()); err != nil {
		return fmt.Errorf("simulate GPU health check failure on %s: %w", s.replacementWorker.Name, err)
	}
	s.runtime.Logf("Node replacement: wrote %s with %s on %s", healthCheckInjectErrorMarker, healthCheckInjectErrorResolution, s.replacementWorker.Name)
	return nil
}

func healthCheckInjectErrorCommand() string {
	return fmt.Sprintf("mkdir -p %s && printf '%%s\\n' %s > %s",
		framework.ShellQuote(path.Dir(healthCheckInjectErrorMarker)),
		framework.ShellQuote(healthCheckInjectErrorResolution),
		framework.ShellQuote(healthCheckInjectErrorMarker))
}

// The marker lives on the original node's disk, so it disappears with the node.
// Removing it matters when the node was never replaced: a leftover marker fails
// every later GPU prolog on that node, so the removal is retried before giving up.
func (s *NodeReplacement) removeHealthCheckInjectErrorMarker(ctx context.Context) error {
	if s.replacementWorker.Name == "" {
		return fmt.Errorf("remove health check fault marker: worker is not selected")
	}
	marker := framework.ShellQuote(healthCheckInjectErrorMarker)
	command := fmt.Sprintf("rm -f %s && test ! -e %s", marker, marker)
	if _, err := s.runtime.Worker(s.replacementWorker).RunWithDefaultRetry(ctx, command); err != nil {
		return fmt.Errorf("remove health check fault marker from %s: %w", s.replacementWorker.Name, err)
	}
	return nil
}

func (s *NodeReplacement) theNodeIsDrainedWithANodeProblemReason(ctx context.Context) error {
	return s.waitForHealthCheckDrain(ctx, nil)
}

func (s *NodeReplacement) waitForHealthCheckDrain(ctx context.Context, guard func(context.Context) error) error {
	workerName := s.replacementWorker.Name
	configuration, err := s.slurm.Configuration(ctx)
	if err != nil {
		return err
	}
	timeout, err := periodicHealthCheckWait(configuration)
	if err != nil {
		return err
	}
	s.runtime.Logf("Node replacement: waiting up to %s for Slurm's periodic health check to drain %s", timeout, workerName)
	err = s.runtime.WaitFor(ctx, "simulated health check drain", timeout, framework.DefaultPollInterval, func(waitCtx context.Context) (bool, error) {
		if guard != nil {
			if err := guard(waitCtx); err != nil {
				return false, err
			}
		}
		node, err := s.slurm.NodeInfo(waitCtx, workerName)
		if err != nil {
			return false, err
		}
		if !node.HasStateFlag("DRAIN") || !healthCheckDrainReasonMatches(node.Reason) {
			return false, fmt.Errorf("worker %s simulated health check drain pending: state=%s reason=%q instance=%s",
				workerName, node.State, node.Reason, node.InstanceID)
		}
		return true, nil
	})
	node, stateErr := s.slurm.NodeInfo(ctx, workerName)
	if stateErr == nil {
		s.runtime.Logf("Worker state after waiting for the health check drain: name=%s state=%s reason=%s instance_id=%s",
			node.Name, node.State, node.Reason, node.InstanceID)
	}
	if err != nil {
		return fmt.Errorf("wait for %s to be drained with a node problem reason from the simulated health check failure: %w", workerName, err)
	}
	return nil
}

// healthCheckDrainReasonMatches accepts a drain caused by the simulated failure only: the
// [node_problem] prefix is what makes soperator replace the node, and the inject_error check
// name proves the marker, not a real failure, drained it. The check name, resolution text and
// the [prolog]/[hc_program] context are left out: they may change or vary with cluster activity.
func healthCheckDrainReasonMatches(reason string) bool {
	return strings.HasPrefix(reason, nodeReplacementHealthCheckReason) &&
		strings.Contains(reason, healthCheckInjectErrorReasonPart)
}

// A simulated failure must end in a replacement unless it never took effect.
// Only a drained worker on the original host proves the product noticed it.
func (s *NodeReplacement) finishHealthCheckReplacement(ctx context.Context) error {
	removeErr := s.removeHealthCheckInjectErrorMarker(ctx)
	host, present, err := s.kubectl.NodeIfPresent(ctx, s.original.NodeName)
	if err != nil {
		return errors.Join(removeErr, fmt.Errorf("inspect original health check host: %w", err))
	}
	if present && host.UID == s.original.NodeUID && host.DeletionTimestamp == nil {
		node, err := s.slurm.NodeInfoOnce(ctx, s.original.WorkerName)
		if err != nil {
			return errors.Join(removeErr, fmt.Errorf("inspect worker after simulated health check failure: %w", err))
		}
		if node.InstanceID == s.original.InstanceID && !node.HasStateFlag("DRAIN") {
			return removeErr
		}
	}
	if err := s.waitForReplacement(ctx, nodeReplacementRemoveTimeout+nodeReplacementReadyTimeout, nil); err != nil {
		return errors.Join(removeErr, err)
	}
	return nil
}

func (s *NodeReplacement) theReplacementNodePassesGPUValidation(ctx context.Context) error {
	if err := framework.RunTargetedWorkerSmoke(ctx, s.runtime, s.replacementWorker); err != nil {
		node, stateErr := s.slurm.NodeInfo(ctx, s.replacementWorker.Name)
		if stateErr == nil {
			s.runtime.Logf("Replacement worker state after failed final validation: name=%s state=%s reason=%s instance_id=%s",
				node.Name, node.State, node.Reason, node.InstanceID)
		}
		return fmt.Errorf("validate replacement worker is operational from login node: %w", err)
	}
	return nil
}

func (s *NodeReplacement) theReplacementCPUWorkerIsOperational(ctx context.Context) error {
	return framework.RunTargetedWorkerSmoke(ctx, s.runtime, s.replacementWorker)
}

func (s *NodeReplacement) cancelJob(ctx context.Context, maintenanceJobID string) error {
	if maintenanceJobID == "" {
		return nil
	}

	if err := s.slurm.CancelJob(ctx, maintenanceJobID, 0); err != nil {
		return fmt.Errorf("cancel maintenance job %s: %w", maintenanceJobID, err)
	}
	return nil
}
