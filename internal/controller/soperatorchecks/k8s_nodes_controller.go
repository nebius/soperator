package soperatorchecks

import (
	"context"
	"fmt"
	"maps"
	"time"

	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	check "nebius.ai/slurm-operator/internal/check"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/controller/reconciler"
	"nebius.ai/slurm-operator/internal/controllerconfig"
)

var (
	K8SNodesControllerName = "soperatorchecks.k8snodes"
)

type K8SNodesController struct {
	*reconciler.Reconciler
	// NotReadyTimeout is the duration after which a NotReady node will be deleted.
	// Nodes can be NotReady for more than 10 minutes when GPU operator is starting on the node.
	NotReadyTimeout time.Duration
	// DeleteNotReadyNodes indicates whether NotReady nodes should be deleted after the NotReady timeout is reached.
	// If false, they will be marked as NotReady but not deleted.
	DeleteNotReadyNodes       bool
	MaintenanceConditionTypes MaintenanceConditionTypes
	nodeLabelMatcher          *check.NodeLabelMatcher
}

func NewK8SNodesController(
	client client.Client,
	scheme *runtime.Scheme,
	recorder record.EventRecorder,
	notReadyTimeout time.Duration,
	deleteNotReadyNodes bool,
	maintenanceConditionTypes MaintenanceConditionTypes,
	maintenanceIgnoreNodeLabels string,
) *K8SNodesController {
	r := reconciler.NewReconciler(client, scheme, recorder)

	nodeLabelMatcher, err := check.NewNodeLabelMatcher(maintenanceIgnoreNodeLabels)
	if err != nil {
		ctrl.Log.WithName("K8SNodesController").Error(err, "failed to parse maintenance ignore node labels, continuing without label filtering", "maintenanceIgnoreNodeLabels", maintenanceIgnoreNodeLabels)
		nodeLabelMatcher, _ = check.NewNodeLabelMatcher("")
	}

	return &K8SNodesController{
		Reconciler:                r,
		NotReadyTimeout:           notReadyTimeout,
		DeleteNotReadyNodes:       deleteNotReadyNodes,
		MaintenanceConditionTypes: maintenanceConditionTypesOrDefault(maintenanceConditionTypes),
		nodeLabelMatcher:          nodeLabelMatcher,
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *K8SNodesController) SetupWithManager(mgr ctrl.Manager,
	maxConcurrency int, cacheSyncTimeout time.Duration) error {

	return ctrl.NewControllerManagedBy(mgr).Named(K8SNodesControllerName).
		For(&corev1.Node{}, builder.WithPredicates(predicate.Funcs{
			UpdateFunc: func(e event.UpdateEvent) bool {
				oldNode := e.ObjectOld.(*corev1.Node)
				newNode := e.ObjectNew.(*corev1.Node)

				// Extract the desired conditions from both old and new nodes
				// and compare them to determine if reconciliation is needed
				// based on the conditions changing
				populateConditions := func(conditions []corev1.NodeCondition) map[corev1.NodeConditionType]corev1.NodeCondition {
					condMap := make(map[corev1.NodeConditionType]corev1.NodeCondition)

					for _, condition := range conditions {
						if !r.watchesCondition(condition.Type) {
							continue
						}

						// Ignore LastHeartbeatTime
						condition.LastHeartbeatTime = v1.Time{}

						condMap[condition.Type] = condition
					}

					return condMap
				}

				oldConditions := populateConditions(oldNode.Status.Conditions)
				newConditions := populateConditions(newNode.Status.Conditions)

				return !maps.Equal(oldConditions, newConditions)
			},
			CreateFunc: func(e event.CreateEvent) bool {
				return true
			},
			DeleteFunc: func(e event.DeleteEvent) bool {
				return false
			},
			GenericFunc: func(e event.GenericEvent) bool {
				return true
			},
		})).
		WithOptions(controllerconfig.ControllerOptions(maxConcurrency, cacheSyncTimeout)).
		Complete(controllerconfig.NamedReconciler(K8SNodesControllerName, r))
}

func (c *K8SNodesController) watchesCondition(conditionType corev1.NodeConditionType) bool {
	switch conditionType {
	case consts.SlurmNodeDrain, consts.SlurmNodeReboot, consts.HardwareIssuesSuspected,
		consts.SoperatorChecksK8SNodeDegraded, consts.SoperatorChecksK8SNodeMaintenance, corev1.NodeReady:
		return true
	default:
		return c.MaintenanceConditionTypes.Contains(conditionType)
	}
}

func (c *K8SNodesController) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithName("K8SNodesController.reconcile")
	logger.Info("Running k8s nodes controller")

	k8sNode, err := getK8SNode(ctx, c.Client, req.Name)
	if err != nil {
		if client.IgnoreNotFound(err) == nil {
			logger.V(1).Info("K8S node not found, skipping reconciliation")
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get k8s node: %w", err)
	}

	if err := c.processDrainCondition(ctx, k8sNode); err != nil {
		return ctrl.Result{}, fmt.Errorf("process drain condition: %w", err)
	}

	if err := c.processRebootCondition(ctx, k8sNode); err != nil {
		return ctrl.Result{}, fmt.Errorf("process reboot condition: %w", err)
	}

	if c.DeleteNotReadyNodes {
		if err := c.processNotReadyCondition(ctx, k8sNode); err != nil {
			return ctrl.Result{}, fmt.Errorf("process NotReady condition: %w", err)
		}

		if requeueAfter := c.requeueDurationForNotReady(k8sNode); requeueAfter > 0 {
			logger.Info("requeuing reconciliation for NotReady node", "requeueAfter", requeueAfter)
			return ctrl.Result{RequeueAfter: requeueAfter}, nil
		}
	}

	return ctrl.Result{}, nil
}

func (c *K8SNodesController) processDrainCondition(ctx context.Context, k8sNode *corev1.Node) error {
	logger := log.FromContext(ctx).WithName("K8SNodesController.processDrainCondition")
	logger.Info("processing drain condition")

	if c.nodeLabelMatcher.ShouldIgnoreNode(k8sNode) {
		logger.Info("skipping drain condition processing due to ignored labels",
			"node", k8sNode.Name,
			"nodeLabels", k8sNode.Labels,
			"ignoredLabels", c.nodeLabelMatcher.GetIgnoredLabels())
		return nil
	}

	var (
		drainCondition          corev1.NodeCondition
		maintenanceCondition    corev1.NodeCondition
		hardwareIssuesCondition corev1.NodeCondition
	)
	for _, cond := range k8sNode.Status.Conditions {
		if cond.Type == consts.SlurmNodeDrain {
			drainCondition = cond
		}
		if cond.Type == consts.SoperatorChecksK8SNodeMaintenance {
			maintenanceCondition = cond
		}
		if cond.Type == consts.HardwareIssuesSuspected {
			hardwareIssuesCondition = cond
		}
	}

	logger = logger.WithValues("maintenanceCondition", maintenanceCondition, "drainCondition", drainCondition)
	if check.IsConditionFalseOrEmpty(drainCondition) {
		if check.IsConditionTrue(hardwareIssuesCondition) {
			logger.Info("hardware issues suspected, setting SlurmNodeDrain: true")
			return setK8SNodeCondition(ctx, c.Client, k8sNode.Name, newNodeCondition(
				consts.SlurmNodeDrain,
				corev1.ConditionTrue,
				consts.ReasonNodeNeedDrain,
				consts.MessageHardwareIssuesSuspected,
			))
		}

		if check.IsConditionFalseOrEmpty(maintenanceCondition) {
			logger.Info("no action needed: no maintenance condition")
			return nil
		}

		logger.Info("setting SlurmNodeDrain: true")
		return setK8SNodeCondition(ctx, c.Client, k8sNode.Name, newNodeCondition(
			consts.SlurmNodeDrain,
			corev1.ConditionTrue,
			consts.ReasonNodeNeedDrain,
			consts.MessageMaintenanceScheduled,
		))
	}
	if drainCondition.Reason != string(consts.ReasonNodeDrained) {
		logger.Info("no action needed: still draining")
		return nil
	}
	if maintenanceCondition.Status != corev1.ConditionTrue {
		if check.IsConditionTrue(hardwareIssuesCondition) {
			// Deleting the node here would make the platform skip Compute SetUnhealthy,
			// so the host would never be reported and the replacement could land on it again.
			logger.Info("hardware issues suspected, keeping node drained until the platform replaces it")
			return nil
		}
		logger.Info("setting SlurmNodeDrain: false")
		return setK8SNodeCondition(ctx, c.Client, k8sNode.Name, newNodeCondition(
			consts.SlurmNodeDrain,
			corev1.ConditionFalse,
			consts.ReasonNodeRebooted,
			consts.MessageNodeIsRebooted,
		))
	}

	logger.V(1).Info("deleting k8s node")
	return c.deleteK8SNode(ctx, k8sNode)
}

func (c *K8SNodesController) processRebootCondition(ctx context.Context, k8sNode *corev1.Node) error {
	logger := log.FromContext(ctx).WithName("K8SNodesController.processRebootCondition")
	logger.Info("processing reboot condition")

	var (
		rebootCondition   corev1.NodeCondition
		degradedCondition corev1.NodeCondition
	)
	for _, cond := range k8sNode.Status.Conditions {
		if cond.Type == consts.SlurmNodeReboot {
			rebootCondition = cond
		}
		if cond.Type == consts.SoperatorChecksK8SNodeDegraded {
			degradedCondition = cond
		}
	}
	if check.IsConditionFalseOrEmpty(rebootCondition) {
		if check.IsConditionFalseOrEmpty(degradedCondition) {
			logger.Info("no action needed: no reboot reason")
			return nil
		}

		if rebootCondition.LastTransitionTime.Time.Before(degradedCondition.LastTransitionTime.Time) {
			logger.Info("setting SlurmNodeReboot: true")
			return setK8SNodeCondition(ctx, c.Client, k8sNode.Name, newNodeCondition(
				consts.SlurmNodeReboot,
				corev1.ConditionTrue,
				consts.ReasonNodeNeedReboot,
				consts.MessageSlurmNodeDegraded,
			))
		}
	}
	if rebootCondition.Reason != string(consts.ReasonNodeRebooted) {
		logger.Info("no action needed: still rebooting")
		return nil
	}

	logger.Info("setting SlurmNodeReboot: false, SlurmNodeDrain: false, K8SNodeDegraded: false")
	return setK8SNodeConditions(ctx, c.Client, k8sNode.Name,
		newNodeCondition(
			consts.SlurmNodeReboot,
			corev1.ConditionFalse,
			consts.ReasonNodeRebooted,
			consts.MessageNodeIsRebooted,
		),
		newNodeCondition(
			consts.SlurmNodeDrain,
			corev1.ConditionFalse,
			consts.ReasonNodeRebooted,
			consts.MessageNodeIsRebooted,
		),
		newNodeCondition(
			consts.SoperatorChecksK8SNodeDegraded,
			corev1.ConditionFalse,
			consts.ReasonNodeRebooted,
			consts.MessageNodeIsRebooted,
		),
	)
}

func (c *K8SNodesController) processNotReadyCondition(ctx context.Context, k8sNode *corev1.Node) error {
	logger := log.FromContext(ctx).WithName("K8SNodesController.processNotReadyCondition")
	logger.Info("processing NotReady condition")

	var readyCondition corev1.NodeCondition
	for _, cond := range k8sNode.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			readyCondition = cond
			break
		}
	}

	if readyCondition.Status == corev1.ConditionTrue || readyCondition.Type == "" {
		logger.Info("node is ready or condition not found, no action needed")
		return nil
	}

	notReadyDuration := time.Since(readyCondition.LastTransitionTime.Time)
	if notReadyDuration < c.NotReadyTimeout {
		return nil
	}

	logger.Info("node is NotReady for more than configured timeout",
		"duration", notReadyDuration, "timeout", c.NotReadyTimeout)

	logger.Info("deleting k8s node due to NotReady status")
	return c.deleteK8SNode(ctx, k8sNode)
}

func (c *K8SNodesController) requeueDurationForNotReady(k8sNode *corev1.Node) time.Duration {
	var readyCondition corev1.NodeCondition
	for _, cond := range k8sNode.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			readyCondition = cond
			break
		}
	}

	if readyCondition.Status == corev1.ConditionTrue || readyCondition.Type == "" {
		return 0
	}

	notReadyDuration := time.Since(readyCondition.LastTransitionTime.Time)
	if notReadyDuration < c.NotReadyTimeout {
		return c.NotReadyTimeout - notReadyDuration + 30*time.Second
	}

	return 0
}

func (c *K8SNodesController) deleteK8SNode(ctx context.Context, k8sNode *corev1.Node) error {
	if err := c.Client.Delete(ctx, k8sNode); client.IgnoreNotFound(err) != nil {
		// If the error is not found that means that during reconciliation
		// that node was deleted. We don't need an error in that case.
		return fmt.Errorf("delete k8s node: %w", err)
	}
	return nil
}
