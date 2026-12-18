package soperatorchecks

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/controller/reconciler"
	"nebius.ai/slurm-operator/internal/controllerconfig"
	"nebius.ai/slurm-operator/internal/slurmapi"
)

const (
	SlurmNodesControllerName = "soperatorchecks.slurmnodes"
)

type SlurmNodesController struct {
	*reconciler.Reconciler
	slurmAPIClients        *slurmapi.ClientSet
	requeueAfter           time.Duration
	enabledNodeReplacement bool
	// Uncached reader for the worker pod behind getSlurmNodeAssignmentTime. That read decides whether
	// a drained slurm node has since been reassigned to a fresh compute instance, and this reconcile
	// is driven by slurm API polling rather than pod events, so nothing guarantees the reassignment
	// has reached the cache yet. A stale pod there makes the controller suspect hardware issues on a
	// healthy new instance and replace it for nothing.
	apiReader                 client.Reader
	MaintenanceConditionTypes MaintenanceConditionTypes
}

func NewSlurmNodesController(
	client client.Client,
	scheme *runtime.Scheme,
	recorder record.EventRecorder,
	slurmAPIClients *slurmapi.ClientSet,
	requeueAfter time.Duration,
	enabledNodeReplacement bool,
	apiReader client.Reader,
	maintenanceConditionTypes MaintenanceConditionTypes,
) *SlurmNodesController {
	r := reconciler.NewReconciler(client, scheme, recorder)

	return &SlurmNodesController{
		Reconciler:                r,
		slurmAPIClients:           slurmAPIClients,
		requeueAfter:              requeueAfter,
		enabledNodeReplacement:    enabledNodeReplacement,
		apiReader:                 apiReader,
		MaintenanceConditionTypes: maintenanceConditionTypesOrDefault(maintenanceConditionTypes),
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *SlurmNodesController) SetupWithManager(mgr ctrl.Manager,
	maxConcurrency int, cacheSyncTimeout time.Duration) error {

	return ctrl.NewControllerManagedBy(mgr).Named(SlurmNodesControllerName).
		For(&slurmv1.SlurmCluster{}, builder.WithPredicates(predicate.Funcs{
			CreateFunc: func(e event.CreateEvent) bool {
				return true
			},
			DeleteFunc: func(e event.DeleteEvent) bool {
				return false
			},
			UpdateFunc: func(e event.UpdateEvent) bool {
				return false
			},
			GenericFunc: func(e event.GenericEvent) bool {
				return false
			},
		})).
		WithOptions(controllerconfig.ControllerOptions(maxConcurrency, cacheSyncTimeout)).
		Complete(controllerconfig.NamedReconciler(SlurmNodesControllerName, r))
}

func (c *SlurmNodesController) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithName("SlurmNodesController.reconcile")

	logger.Info("Running slurm nodes controller")

	if err := c.processK8SNodesMaintenance(ctx); err != nil {
		logger.Error(err, "Process K8S node maintenance produced an error")
		return ctrl.Result{}, err
	}

	// An unreachable cluster must not block remediation on the others: the degraded nodes that
	// were found are processed first, and the listing error is returned afterwards.
	degradedNodes, findErr := c.findDegradedNodes(ctx)
	if findErr != nil {
		logger.Error(findErr, "Find degraded nodes produced an error")
	}

	logger.Info(fmt.Sprintf("found %d degraded nodes", len(degradedNodes)))
	var errs []error
	for slurmClusterName, nodes := range degradedNodes {
		for _, node := range nodes {
			if err := c.processDegradedNode(ctx, slurmClusterName, node); err != nil {
				errs = append(errs, err)
			}
		}
	}

	if err := errors.Join(errs...); err != nil {
		logger.Error(err, "Process degraded nodes produced an error")
		return ctrl.Result{}, errors.Join(findErr, err)
	}
	if findErr != nil {
		return ctrl.Result{}, findErr
	}

	// Set RequeueAfter so SlurmNodesController can perform periodical checks against
	// slurm nodes to find degraded nodes and k8s nodes to find maintenance.
	return ctrl.Result{RequeueAfter: c.requeueAfter}, nil
}

// findDegradedNodes collects the drained nodes with a well-known reason from every registered
// cluster. A cluster whose node listing fails is skipped and reported in the returned error, so
// the degraded nodes of the clusters that did respond are still returned.
// TODO: filter slurmNodes by supported slurm clusters
func (c *SlurmNodesController) findDegradedNodes(ctx context.Context) (map[types.NamespacedName][]slurmapi.Node, error) {
	degradedNodes := make(map[types.NamespacedName][]slurmapi.Node)

	var errs []error
	for slurmClusterName, slurmAPIClient := range c.slurmAPIClients.GetClients() {
		slurmNodes, err := slurmAPIClient.ListNodes(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("list nodes of slurm cluster %s: %w", slurmClusterName, err))
			continue
		}

		for _, node := range slurmNodes {
			if _, ok := node.States[api.V0044NodeStateDRAIN]; !ok {
				// Node is not drained, skipping
				continue
			}

			if node.Reason == nil {
				// Node is drained with no reason, skipping
				continue
			}

			for _, wellKnownReason := range consts.SlurmNodeReasonsList {
				if strings.Contains(node.Reason.Reason, wellKnownReason) {
					// For simplicity, we keep only well known part
					node.Reason.OriginalReason = node.Reason.Reason
					node.Reason.Reason = wellKnownReason

					nodes := degradedNodes[slurmClusterName]
					nodes = append(nodes, node)
					degradedNodes[slurmClusterName] = nodes
					break
				}
			}
		}
	}

	return degradedNodes, errors.Join(errs...)
}

func (c *SlurmNodesController) processDegradedNode(
	ctx context.Context,
	slurmClusterName types.NamespacedName,
	node slurmapi.Node,
) error {

	k8sNode, err := getK8SNode(ctx, c.Client, node.InstanceID)
	if err != nil {
		return client.IgnoreNotFound(fmt.Errorf("get k8s node: %w", err))
	}

	switch node.Reason.Reason {
	case consts.SlurmNodeReasonKillTaskFailed, consts.SlurmNodeReasonNodeReboot:
		return c.processKillTaskFailed(ctx, k8sNode, slurmClusterName, node)
	case consts.SlurmNodeReasonNodeReplacement:
		return c.processSlurmNodeMaintenance(ctx, k8sNode, slurmClusterName, node.Name)
	case consts.SlurmHardwareReasonHC:
		return c.processSetUnhealthy(ctx, k8sNode, slurmClusterName, node)
	case consts.SlurmNodeReasonHC:
		return c.processHealthCheckFailed(ctx, k8sNode, slurmClusterName, node, node.Reason)
	default:
		log.FromContext(ctx).WithName("SlurmNodesController.processDegradedNode").Info(
			"unknown node reason",
			"nodeName", node.Name,
			"reason", node.Reason.Reason,
			"instanceID", node.InstanceID)
		return nil
	}
}

func (c *SlurmNodesController) processSetUnhealthy(
	ctx context.Context,
	k8sNode *corev1.Node,
	slurmClusterName types.NamespacedName,
	slurmNode slurmapi.Node,
) error {
	logger := log.FromContext(ctx).WithName("SlurmNodesController.processSetUnhealthy")

	if !c.enabledNodeReplacement {
		logger.Info("Skipping extensive check failed processing, node replacement is disabled")
		return nil
	}

	assignmentTime, err := c.getSlurmNodeAssignmentTime(ctx, slurmClusterName, slurmNode.Name)
	if err != nil {
		return fmt.Errorf("get slurm node assignment time: %w", err)
	}

	if slurmNode.Reason.ChangedAt.Before(k8sNode.CreationTimestamp.Time) ||
		assignmentTime.After(slurmNode.Reason.ChangedAt) {
		logger.Info(
			"Undraining slurm node because current compute instance was assigned after drain",
			"assignmentTime", assignmentTime,
			"drainTime", slurmNode.Reason.ChangedAt,
			"currentInstanceID", slurmNode.InstanceID,
			"k8sNodeName", k8sNode.Name,
			"k8sNodeCreationTime", k8sNode.CreationTimestamp.Time,
		)
		return c.undrainSlurmNode(ctx, slurmClusterName, slurmNode.Name)
	}

	// If HardwareIssuesSuspected is already set to True, no-op
	var suspected corev1.NodeCondition
	for _, cond := range k8sNode.Status.Conditions {
		if cond.Type == consts.HardwareIssuesSuspected {
			suspected = cond
			break
		}
	}
	if suspected.Status == corev1.ConditionTrue {
		logger.V(1).Info("Skip, hardware issues already suspected")
		return nil
	}

	slurmNodesAreFullyDrained, err := c.slurmNodesFullyDrained(ctx, k8sNode.Name)
	if err != nil {
		return fmt.Errorf("check that nodes are fully drained before setting unhealthy: %w", err)
	}
	if !slurmNodesAreFullyDrained {
		logger.V(1).Info("Skipping unhealthy condition until slurm nodes are fully drained")
		return nil
	}

	cond := newNodeCondition(
		consts.HardwareIssuesSuspected,
		corev1.ConditionTrue,
		consts.ReasonGPUHealthCheckFailed,
		hardwareIssuesMessage(slurmNode),
	)

	if err := setK8SNodeCondition(ctx, c.Client, k8sNode.Name, cond); err != nil {
		return fmt.Errorf("set k8s node condition: %w", err)
	}

	return nil
}

// hardwareIssuesMessage builds the HardwareIssuesSuspected message.
// The platform forwards it to Compute SetUnhealthy as the required description, so it must never be empty:
// the drain reason names the failed check, the node comment adds detail when a check wrote one.
func hardwareIssuesMessage(slurmNode slurmapi.Node) consts.MessageConditionType {
	var parts []string
	if slurmNode.Reason != nil {
		if reason := strings.TrimSpace(slurmNode.Reason.OriginalReason); reason != "" {
			parts = append(parts, reason)
		} else if reason := strings.TrimSpace(slurmNode.Reason.Reason); reason != "" {
			parts = append(parts, reason)
		}
	}
	if comment := strings.TrimSpace(slurmNode.Comment); comment != "" {
		parts = append(parts, comment)
	}
	if len(parts) == 0 {
		return consts.MessageHardwareIssuesSuspected
	}
	message := strings.Join(parts, "; ")
	if len(message) > MaxMessageLength {
		message = message[:MaxMessageLength]
	}
	return consts.MessageConditionType(message)
}

func (c *SlurmNodesController) getSlurmNodeAssignmentTime(
	ctx context.Context,
	slurmClusterName types.NamespacedName,
	slurmNodeName string,
) (time.Time, error) {
	logger := log.FromContext(ctx).WithName("SlurmNodesController.getSlurmNodeAssignmentTime")

	workerPod := &corev1.Pod{}
	if err := c.apiReader.Get(ctx, client.ObjectKey{
		Namespace: slurmClusterName.Namespace,
		Name:      slurmNodeName,
	}, workerPod); err != nil {
		if client.IgnoreNotFound(err) == nil {
			logger.V(1).Info(
				"Worker pod not found, assignment time is unknown",
				"slurmCluster", slurmClusterName,
				"slurmNodeName", slurmNodeName,
			)
			return time.Time{}, nil
		}
		return time.Time{}, fmt.Errorf("get worker pod: %w", err)
	}

	for _, condition := range workerPod.Status.Conditions {
		if condition.Type != corev1.PodScheduled || condition.Status != corev1.ConditionTrue {
			continue
		}
		if condition.LastTransitionTime.IsZero() {
			logger.V(1).Info(
				"Worker pod has PodScheduled=True without transition time, assignment time is unknown",
				"namespace", workerPod.Namespace,
				"name", workerPod.Name,
			)
			return time.Time{}, nil
		}
		return condition.LastTransitionTime.Time, nil
	}

	logger.V(1).Info(
		"Worker pod has no successful PodScheduled condition, assignment time is unknown",
		"namespace", workerPod.Namespace,
		"name", workerPod.Name,
	)
	return time.Time{}, nil
}

func (c *SlurmNodesController) processHealthCheckFailed(
	ctx context.Context,
	k8sNode *corev1.Node,
	slurmClusterName types.NamespacedName,
	slurmNode slurmapi.Node,
	nodeReason *slurmapi.NodeReason,
) error {
	logger := log.FromContext(ctx).WithName("SlurmNodesController.processHealthCheckFailed")

	if !c.enabledNodeReplacement {
		logger.V(1).Info("Skipping health check failed processing, node replacement is disabled")
		return nil
	}

	// Make sure is drained because of a health check failure.
	_, _, err := parseHealthCheckReason(nodeReason.OriginalReason)
	if err != nil {
		return fmt.Errorf("parse health check reason: %w", err)
	}

	logger.Info("Setting unhealthy after health check failure")
	return c.processSetUnhealthy(ctx, k8sNode, slurmClusterName, slurmNode)
}

// https://github.com/kubernetes/apimachinery/blob/release-1.33/pkg/apis/meta/v1/types.go#L1640
const MaxReasonLength = 1024

// https://github.com/kubernetes/apimachinery/blob/release-1.33/pkg/apis/meta/v1/types.go#L1648C29-L1648C44
const MaxMessageLength = 32768

var reasonRegex = regexp.MustCompile(`^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$`)

func parseHealthCheckReason(healthCheckReason string) (consts.ReasonConditionType, consts.MessageConditionType, error) {
	// Split the string into reason and message
	parts := strings.SplitN(healthCheckReason, ": ", 2)
	if len(parts) != 2 {
		return "", "", fmt.Errorf("invalid healthCheckReason format")
	}

	// Extract reason and message
	rawReason := strings.TrimPrefix(parts[0], "[node_problem] ")
	message := parts[1]

	// https://github.com/kubernetes/apimachinery/blob/release-1.33/pkg/apis/meta/v1/types.go#L1642
	reason := toCamelCase(rawReason)

	if len(reason) > MaxReasonLength {
		reason = reason[:MaxReasonLength]
	}
	if !reasonRegex.MatchString(reason) {
		return "", "", fmt.Errorf("reason does not match required format")
	}
	if len(message) > MaxMessageLength {
		message = message[:MaxMessageLength]
	}

	return consts.ReasonConditionType(reason), consts.MessageConditionType(message), nil
}

// toCamelCase converts a string to camelCase format
// Removes invalid characters according to ^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$
// and converts to camelCase
func toCamelCase(input string) string {
	if input == "" {
		return ""
	}

	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}

	if regexp.MustCompile(`^[A-Za-z0-9]+$`).MatchString(input) {
		if len(input) > 0 && unicode.IsLetter(rune(input[0])) {
			return strings.ToLower(string(input[0])) + input[1:]
		}
	}

	words := regexp.MustCompile(`[^A-Za-z0-9]+`).Split(input, -1)

	var result strings.Builder
	firstWord := true

	for _, word := range words {
		if word == "" {
			continue
		}

		cleanWord := cleanWord(word)
		if cleanWord == "" {
			continue
		}

		cleanWord = removeLeadingNumbers(cleanWord)
		if cleanWord == "" {
			continue
		}

		if firstWord {
			result.WriteString(strings.ToLower(cleanWord))
			firstWord = false
		} else {
			if len(cleanWord) > 0 {
				result.WriteString(strings.ToUpper(string(cleanWord[0])) + strings.ToLower(cleanWord[1:]))
			}
		}
	}

	finalResult := result.String()

	if finalResult == "" {
		return ""
	}

	if !unicode.IsLetter(rune(finalResult[0])) {
		return ""
	}

	return finalResult
}

// cleanWord removes characters not allowed (keeps only alphanumeric)
func cleanWord(word string) string {
	var result strings.Builder

	for _, r := range word {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			result.WriteRune(r)
		}
	}

	return result.String()
}

// removeLeadingNumbers removes leading digits from the word
func removeLeadingNumbers(word string) string {
	for i, r := range word {
		if !unicode.IsDigit(r) {
			return word[i:]
		}
	}
	return ""
}

func (c *SlurmNodesController) processKillTaskFailed(
	ctx context.Context,
	k8sNode *corev1.Node,
	slurmClusterName types.NamespacedName,
	slurmNode slurmapi.Node,
) error {
	logger := log.FromContext(ctx).WithName("SlurmNodesController.processKillTaskFailed")

	drainWithCondition := func() error {
		if err := c.drainSlurmNodesWithConditionUpdate(
			ctx,
			slurmNode.InstanceID,
			consts.SlurmNodeReasonNodeReboot,
			newNodeCondition(
				consts.SoperatorChecksK8SNodeDegraded,
				corev1.ConditionTrue,
				consts.ReasonNodeNeedReboot,
				consts.MessageSlurmNodeDegraded,
			),
		); err != nil {
			return fmt.Errorf("drain slurm nodes: %w", err)
		}

		return nil
	}

	var degradedCondition corev1.NodeCondition
	for _, cond := range k8sNode.Status.Conditions {
		if cond.Type == consts.SoperatorChecksK8SNodeDegraded {
			degradedCondition = cond
			break
		}
	}

	if degradedCondition == (corev1.NodeCondition{}) {
		// No degraded condition found
		logger.Info("draining because no degraded condition found")
		return drainWithCondition()
	}

	if degradedCondition.Status == corev1.ConditionTrue {
		// Node is still rebooting, skip
		logger.V(1).Info("skip, still rebooting")
		return nil
	}

	logger = logger.WithValues(
		"reasonChangedAt", slurmNode.Reason.ChangedAt.String(),
		"conditionTransitionTime", degradedCondition.LastTransitionTime.Time.String(),
	)
	if slurmNode.Reason.ChangedAt.Before(degradedCondition.LastTransitionTime.Time) {
		logger.V(1).Info("undraining, slurm node drained before degraded condition changed")
		return c.undrainSlurmNode(ctx, slurmClusterName, slurmNode.Name)
	}

	logger.Info("draining, slurm node drained after degraded condition changed")
	return drainWithCondition()
}

func (c *SlurmNodesController) processK8SNodesMaintenance(ctx context.Context) error {
	// Read from the manager cache. This controller already reads Nodes through the cached client
	// elsewhere, so the Node informer holds the whole set anyway; paginating the same data back out
	// of the API server every reconcile only added round-trips and client-side throttling.
	nodes := &corev1.NodeList{}
	if err := c.Client.List(ctx, nodes); err != nil {
		return fmt.Errorf("list k8s nodes: %w", err)
	}

	for _, k8sNode := range nodes.Items {
		drainFn := func(maintenanceCondition corev1.NodeCondition) error {
			logger := log.FromContext(ctx).WithName("SlurmNodesController.processK8SNodesMaintenance").WithValues(
				"node", k8sNode.Name,
				"conditionType", maintenanceCondition.Type,
				"conditionReason", maintenanceCondition.Reason,
				"conditionMessage", maintenanceCondition.Message,
			)
			kind, err := maintenanceKind(maintenanceCondition)
			if err != nil {
				logger.V(1).Info("Maintenance kind is unknown, draining without it", "error", err.Error())
			}
			reason := maintenanceDrainReason(kind)
			logger.V(1).Info("Maintenance is scheduled", "drainReason", reason)

			return c.drainSlurmNodesWithConditionUpdate(
				ctx,
				k8sNode.Name,
				reason,
				newNodeCondition(
					consts.SoperatorChecksK8SNodeMaintenance,
					corev1.ConditionTrue,
					consts.ReasonNodeDraining,
					consts.MessageMaintenanceScheduled,
				),
			)
		}

		if err := c.processMaintenance(ctx, &k8sNode, drainFn, nil); err != nil {
			return fmt.Errorf("process maintenance: %w", err)
		}
	}

	return nil
}

func (c *SlurmNodesController) processSlurmNodeMaintenance(
	ctx context.Context,
	k8sNode *corev1.Node,
	slurmClusterName types.NamespacedName,
	slurmNodeName string) error {

	undrainFn := func() error {
		return c.undrainSlurmNode(ctx, slurmClusterName, slurmNodeName)
	}

	return c.processMaintenance(ctx, k8sNode, nil, undrainFn)
}

func (c *SlurmNodesController) processMaintenance(
	ctx context.Context,
	k8sNode *corev1.Node,
	drainFn func(maintenanceCondition corev1.NodeCondition) error,
	undrainFn func() error,
) error {
	if drainFn == nil {
		drainFn = func(corev1.NodeCondition) error { return nil }
	}
	if undrainFn == nil {
		undrainFn = func() error { return nil }
	}

	// HardwareIssuesSuspected is deliberately not a maintenance condition: the platform replaces such
	// nodes itself after Compute SetUnhealthy succeeds, so soperator must keep the K8s node alive.
	maintenanceCondition, scheduled := c.MaintenanceConditionTypes.scheduledBy(k8sNode)
	if !scheduled {
		return undrainFn()
	}

	if maintenanceCondition.Type == consts.DeprecatedMaintenanceConditionType {
		log.FromContext(ctx).WithName("SlurmNodesController.processMaintenance").Info(
			"Maintenance is reported by the deprecated node condition",
			"node", k8sNode.Name,
			"conditionType", maintenanceCondition.Type,
			"replacementConditionType", consts.ComputeMaintenanceConditionType,
		)
	}

	return drainFn(maintenanceCondition)
}

func (c *SlurmNodesController) drainSlurmNodesWithConditionUpdate(
	ctx context.Context,
	k8sNodeName string,
	reason string,
	condition corev1.NodeCondition,
) error {

	if err := c.drainSlurmNodes(ctx, k8sNodeName, reason); err != nil {
		return fmt.Errorf("drain slurm nodes: %w", err)
	}

	slurmNodesAreFullyDrained, err := c.slurmNodesFullyDrained(ctx, k8sNodeName)
	if err != nil {
		return fmt.Errorf("check that nodes are fully drained: %w", err)
	}

	if !slurmNodesAreFullyDrained {
		// Wait until all slurm nodes are drained.
		return nil
	}

	if err := setK8SNodeCondition(
		ctx,
		c.Client,
		k8sNodeName,
		condition,
	); err != nil {
		return fmt.Errorf("set k8s node condition: %w", err)
	}

	return nil
}

func (c *SlurmNodesController) drainSlurmNodes(
	ctx context.Context,
	k8sNodeName string,
	reason string,
) error {
	workerPodList, err := c.listWorkerPods(ctx, k8sNodeName)
	if err != nil {
		return err
	}

	var errs []error
	for _, pod := range workerPodList.Items {
		slurmClusterName := types.NamespacedName{
			Namespace: pod.Namespace,
			Name:      pod.Labels[consts.LabelInstanceKey],
		}

		err := c.drainSlurmNode(ctx, slurmClusterName, pod.Name, reason)
		if err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

func (c *SlurmNodesController) drainSlurmNode(
	ctx context.Context,
	slurmClusterName types.NamespacedName,
	slurmNodeName, reason string,
) error {
	logger := log.FromContext(ctx).WithName("SlurmNodesController.drainSlurmNode").
		WithValues(
			"slurmNodeName", slurmNodeName,
			"drainReason", reason,
			"slurmCluster", slurmClusterName,
		)
	logger.Info("draining slurm node")

	slurmAPIClient, found := c.slurmAPIClients.GetClient(slurmClusterName)
	if !found {
		return fmt.Errorf("slurm cluster %v not found", slurmClusterName)
	}

	resp, err := slurmAPIClient.SlurmV0044PostNodeWithResponse(ctx, slurmNodeName,
		api.V0044UpdateNodeMsg{
			Reason: ptr.To(string(reason)),
			State:  ptr.To([]api.V0044UpdateNodeMsgState{api.V0044UpdateNodeMsgStateDRAIN}),
		},
	)
	if err != nil {
		return fmt.Errorf("post drain slurm node: %w", err)
	}
	if resp.JSON200.Errors != nil && len(*resp.JSON200.Errors) != 0 {
		return fmt.Errorf("post drain returned errors: %v", *resp.JSON200.Errors)
	}

	logger.V(1).Info("slurm node state is updated to DRAIN")
	return nil
}

func (c *SlurmNodesController) slurmNodesFullyDrained(
	ctx context.Context,
	k8sNodeName string,
) (bool, error) {
	logger := log.FromContext(ctx).WithName("SlurmNodesController.slurmNodesFullyDrained")

	logger.Info("checking that slurm nodes are fully drained")
	workerPodList, err := c.listWorkerPods(ctx, k8sNodeName)
	if err != nil {
		return false, err
	}

	for _, pod := range workerPodList.Items {
		logger = logger.WithValues("slurmNode", pod.Name, "instanceKey", pod.Labels[consts.LabelInstanceKey])
		logger.Info("found slurm node")

		slurmClusterName := types.NamespacedName{
			Namespace: pod.Namespace,
			Name:      pod.Labels[consts.LabelInstanceKey],
		}

		node, err := c.getSlurmNode(ctx, slurmClusterName, pod.Name)
		if err != nil {
			return false, err
		}
		logger.Info("slurm node", "nodeStates", node.States)
		if !node.IsDrainState() || (!node.IsIdleState() && !node.IsDownState()) || node.IsCompletingState() {
			logger.Info("slurm node is not fully drained", "nodeStates", node.States)
			return false, nil
		}
		logger.V(1).Info("slurm node is fully drained", "nodeStates", node.States)
	}

	logger.Info("all slurm nodes are fully drained")
	return true, nil
}

func (c *SlurmNodesController) listWorkerPods(
	ctx context.Context,
	k8sNodeName string,
) (*corev1.PodList, error) {

	podList := &corev1.PodList{}
	if err := c.List(ctx, podList,
		client.MatchingFields{"spec.nodeName": k8sNodeName},
		client.MatchingLabels{consts.LabelWorkerKey: consts.LabelWorkerValue}); err != nil {
		return nil, fmt.Errorf("list pods on node %s: %w", k8sNodeName, err)
	}

	return podList, nil
}

func (c *SlurmNodesController) undrainSlurmNode(
	ctx context.Context,
	slurmClusterName types.NamespacedName,
	slurmNodeName string,
) error {
	logger := log.FromContext(ctx).WithName("SlurmNodesController.undrainSlurmNode").V(1).
		WithValues(
			"slurmNodeName", slurmNodeName,
			"slurmCluster", slurmClusterName,
		)
	logger.Info("undraining slurm node")

	slurmAPIClient, found := c.slurmAPIClients.GetClient(slurmClusterName)
	if !found {
		return fmt.Errorf("slurm cluster %v not found", slurmClusterName)
	}

	// Use State=UNDRAIN instead State=RESUME so that DOWN nodes don't become IDLE
	resp, err := slurmAPIClient.SlurmV0044PostNodeWithResponse(ctx, slurmNodeName,
		api.V0044UpdateNodeMsg{
			State: ptr.To([]api.V0044UpdateNodeMsgState{api.V0044UpdateNodeMsgStateUNDRAIN}),
		},
	)
	if err != nil {
		return fmt.Errorf("post undrain slurm node: %w", err)
	}
	if resp.JSON200.Errors != nil && len(*resp.JSON200.Errors) != 0 {
		return fmt.Errorf("post undrain returned errors: %v", *resp.JSON200.Errors)
	}

	logger.V(1).Info("slurm node state is updated to RESUME")
	return nil
}

func (c *SlurmNodesController) getSlurmNode(
	ctx context.Context,
	slurmClusterName types.NamespacedName,
	slurmNodeName string,
) (slurmapi.Node, error) {

	slurmAPIClient, found := c.slurmAPIClients.GetClient(slurmClusterName)
	if !found {
		return slurmapi.Node{}, fmt.Errorf("slurm cluster %v not found", slurmClusterName)
	}

	node, err := slurmAPIClient.GetNode(ctx, slurmNodeName)
	if err != nil {
		return slurmapi.Node{}, fmt.Errorf("get node: %w", err)
	}

	return node, nil
}
