package nodesetcontroller

import (
	"context"
	"fmt"
	"strings"
	"time"

	kruisev1b1 "github.com/openkruise/kruise-api/apps/v1beta1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/check"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/controller/state"
	"nebius.ai/slurm-operator/internal/logfield"
	"nebius.ai/slurm-operator/internal/naming"
	"nebius.ai/slurm-operator/internal/render/common"
	"nebius.ai/slurm-operator/internal/render/worker"
	"nebius.ai/slurm-operator/internal/utils"
	"nebius.ai/slurm-operator/internal/utils/resourcegetter"
	"nebius.ai/slurm-operator/internal/values"
)

const reasonMountIgnored = "MountIgnored"

func (r *NodeSetReconciler) reconcile(ctx context.Context, nodeSet *slurmv1alpha1.NodeSet) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// region Synchronous reconciliation
	{
		kind := nodeSet.GetObjectKind()
		key := client.ObjectKeyFromObject(nodeSet)
		if state.ReconciliationState.Present(kind, key) {
			logger.V(1).Info("Reconciliation skipped, as object is already present in reconciliation state",
				"kind", kind.GroupVersionKind().String(),
				"key", key.String(),
			)
			return ctrl.Result{}, nil
		}

		state.ReconciliationState.Set(kind, key)
		logger.V(1).Info("Reconciliation state set for object",
			"kind", kind.GroupVersionKind().String(),
			"key", key.String(),
		)

		defer func() {
			state.ReconciliationState.Remove(kind, key)
			logger.V(1).Info("Reconciliation state removed for object",
				"kind", kind.GroupVersionKind().String(),
				"key", key.String(),
			)
		}()
	}
	// endregion Synchronous reconciliation

	logger.Info("Starting reconciliation")

	// See static_recreate.go. Runs first, so that failures of the other steps do not block it, and its
	// own failure is returned after them.
	// Deprecated: part of the static worker feature, will be removed together with it.
	recreateAfter, recreateErr := r.recreateRequestedPods(ctx, nodeSet)

	// region Get parental cluster
	var (
		cluster *slurmv1.SlurmCluster
		err     error
	)
	{
		// Migrate legacy annotation to spec.ClusterName if needed.
		if nodeSet.Spec.ClusterName == "" {
			clusterName, hasAnnotation := nodeSet.GetAnnotations()[consts.AnnotationParentalClusterRefName]
			if !hasAnnotation || clusterName == "" {
				err = fmt.Errorf("spec.clusterName must be set")
				logger.Error(err, "No cluster name found")
				return ctrl.Result{}, err
			}
			logger.Info("Migrating cluster name from annotation to spec.clusterName")
			patch := client.MergeFrom(nodeSet.DeepCopy())
			nodeSet.Spec.ClusterName = clusterName
			delete(nodeSet.Annotations, consts.AnnotationParentalClusterRefName)
			if err = r.Patch(ctx, nodeSet, patch); err != nil {
				return ctrl.Result{}, fmt.Errorf("migrating cluster name from annotation: %w", err)
			}
		}
		cluster, err = resourcegetter.GetCluster(ctx, r.Client,
			types.NamespacedName{
				Namespace: nodeSet.Namespace,
				Name:      nodeSet.Spec.ClusterName,
			},
		)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("getting parental cluster: %w", err)
		}
	}
	// endregion Get parental cluster

	if err = r.setUpConditions(ctx, nodeSet); err != nil {
		return ctrl.Result{}, err
	}

	nodeSetValues := values.BuildSlurmNodeSetFrom(
		nodeSet,
		cluster.Name,
		cluster.Spec.Maintenance,
		cluster.Spec.PAMSlurmAdopt,
		cluster.Spec.ExtraLabels,
		cluster.Spec.ExtraAnnotations,
	)

	nodeSets, err := resourcegetter.ListNodeSetsByClusterRef(ctx, r.Client, client.ObjectKeyFromObject(cluster))
	if err != nil {
		logger.Error(err, fmt.Sprintf("Failed to list %s", slurmv1alpha1.KindNodeSet))
		return ctrl.Result{}, fmt.Errorf("listing node sets: %w", err)
	}
	clusterWithGPU := values.BuildClusterWithGPUFromNodeSets(nodeSets)

	// region Ephemeral nodes power state
	var appliedPowerState *slurmv1alpha1.NodeSetPowerState
	ephemeralNodesEnabled := nodeSetValues.EphemeralNodes != nil && *nodeSetValues.EphemeralNodes
	if ephemeralNodesEnabled {
		powerState, err := r.reconcileNodeSetPowerState(ctx, nodeSet)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("reconciling NodeSetPowerState: %w", err)
		}
		// See static_recreate.go.
		// Deprecated: part of the static worker feature, will be removed together with it.
		if err := r.dropOrdinalsBeyondReplicas(ctx, nodeSet, powerState); err != nil {
			return ctrl.Result{}, err
		}
		appliedPowerState = powerState
		nodeSetValues.ActiveNodes = powerState.Spec.ActiveNodes
		logger.V(1).Info("Ephemeral nodes power state reconciled", "activeNodes", powerState.Spec.ActiveNodes)
	}
	// endregion Ephemeral nodes power state

	if err = r.executeReconciliation(ctx, nodeSet, &nodeSetValues, cluster, clusterWithGPU); err != nil {
		return ctrl.Result{}, err
	}

	// Static NodeSets keep a NodeSetPowerState for worker pod recreation requests, see static_recreate.go.
	// Apply static replicas and clear reserved ordinals before activating every ordinal.
	// Deprecated: part of the static worker feature, will be removed together with it.
	if !ephemeralNodesEnabled {
		if err = r.reconcileStaticNodeSetPowerState(ctx, nodeSet); err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile static NodeSetPowerState: %w", err)
		}
	}

	if err = r.updateEphemeralModeAppliedCondition(ctx, nodeSet); err != nil {
		return ctrl.Result{}, fmt.Errorf("updating ephemeral mode applied condition: %w", err)
	}

	// region Maintenance condition
	{
		var condition metav1.Condition
		if check.IsMaintenanceActive(nodeSetValues.Maintenance) {
			condition = metav1.Condition{
				Type:    slurmv1alpha1.ConditionNodeSetStatefulSetTerminated,
				Status:  metav1.ConditionTrue,
				Reason:  "Maintenance",
				Message: "Workers are disabled",
			}
		} else {
			condition = metav1.Condition{
				Type:    slurmv1alpha1.ConditionNodeSetStatefulSetTerminated,
				Status:  metav1.ConditionFalse,
				Reason:  "WorkersEnabled",
				Message: "Workers are enabled",
			}
		}

		if err = r.patchStatus(ctx, nodeSet, func(status *slurmv1alpha1.NodeSetStatus) bool {
			return status.SetCondition(condition)
		}); err != nil {
			return ctrl.Result{}, err
		}
	}
	// endregion Maintenance condition

	// region Validation
	var res ctrl.Result
	if res, err = r.validateResources(ctx, nodeSet, &nodeSetValues); err != nil {
		logger.Error(err, "Failed to validate Slurm workers")
		return ctrl.Result{}, fmt.Errorf("validating Slurm workers: %w", err)
	}
	// endregion Validation

	if appliedPowerState != nil {
		ready, err := r.reconcilePowerStateReady(ctx, nodeSet, &nodeSetValues, appliedPowerState)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !ready {
			res.RequeueAfter = 10 * time.Second
		}
	} else if err := r.clearPowerStateReady(ctx, nodeSet); err != nil {
		return ctrl.Result{}, err
	}

	// region Phase computation
	// Always update phase after validation so it reflects current conditions,
	// even when we are about to requeue.
	if err = r.updatePhase(ctx, nodeSet); err != nil {
		return ctrl.Result{}, err
	}
	// endregion Phase computation

	if recreateErr != nil {
		return ctrl.Result{}, fmt.Errorf("recreate requested worker pods: %w", recreateErr)
	}
	res.RequeueAfter = earliestRequeue(res.RequeueAfter, recreateAfter)
	if res.RequeueAfter > 0 {
		logger.Info("Reconciliation requeued")
		return res, nil
	}

	logger.Info("Finished reconciliation")

	return ctrl.Result{}, nil
}

func (r *NodeSetReconciler) updatePhase(ctx context.Context, nodeSet *slurmv1alpha1.NodeSet) error {
	phase := computePhase(nodeSet)
	if nodeSet.Status.Phase == phase {
		return nil
	}

	return r.patchStatus(ctx, nodeSet, func(status *slurmv1alpha1.NodeSetStatus) bool {
		if status.Phase == phase {
			return false
		}
		status.Phase = phase
		return true
	})
}

// computePhase determines the NodeSet phase based on current conditions.
func computePhase(nodeSet *slurmv1alpha1.NodeSet) string {
	terminated := meta.FindStatusCondition(nodeSet.Status.Conditions, slurmv1alpha1.ConditionNodeSetStatefulSetTerminated)
	if terminated != nil && terminated.Status == metav1.ConditionTrue {
		return slurmv1alpha1.PhaseNodeSetTerminating
	}

	podsReady := meta.FindStatusCondition(nodeSet.Status.Conditions, slurmv1alpha1.ConditionNodeSetPodsReady)
	if podsReady != nil && podsReady.Status == metav1.ConditionTrue {
		return slurmv1alpha1.PhaseNodeSetReady
	}

	// If pods condition exists but is not True, we're actively provisioning
	if podsReady != nil && podsReady.Status == metav1.ConditionFalse {
		return slurmv1alpha1.PhaseNodeSetProvisioning
	}

	return slurmv1alpha1.PhaseNodeSetPending
}

func (r *NodeSetReconciler) setUpConditions(ctx context.Context, nodeSet *slurmv1alpha1.NodeSet) error {
	needToUpdate := false

	for _, conditionType := range []string{
		slurmv1alpha1.ConditionNodeSetConfigUpdated,
		slurmv1alpha1.ConditionNodeSetConfigDynamicUpdated,
		slurmv1alpha1.ConditionNodeSetStatefulSetUpdated,
		slurmv1alpha1.ConditionNodeSetPodsReady,
		slurmv1alpha1.ConditionNodeSetStatefulSetTerminated,
		slurmv1alpha1.ConditionNodeSetEphemeralModeApplied,
	} {
		if meta.FindStatusCondition(nodeSet.Status.Conditions, conditionType) != nil {
			continue
		}

		// Don't do
		//	needToUpdate = needToUpdate || nodeSet.Status.SetCondition
		// This will skip the SetCondition call if needToUpdate is already true.
		// Status.SetCondition checks for existing condition and updates only if there is a change.
		updated := nodeSet.Status.SetCondition(metav1.Condition{
			Type:    conditionType,
			Status:  metav1.ConditionUnknown,
			Reason:  "SetUpCondition",
			Message: "The object is not ready yet.",
		})
		needToUpdate = needToUpdate || updated
	}
	if !needToUpdate {
		return nil
	}

	// A merge patch omits unchanged zero-valued replicas, but a new NodeSet has no
	// status.replicas yet and the CRD requires it when initializing status.
	if err := r.Status().Update(ctx, nodeSet); err != nil {
		log.FromContext(ctx).Error(err, "Failed to update status")
		return fmt.Errorf("update %s status: %w", slurmv1alpha1.KindNodeSet, err)
	}

	return nil
}

func (r *NodeSetReconciler) updateEphemeralModeAppliedCondition(
	ctx context.Context,
	nodeSet *slurmv1alpha1.NodeSet,
) error {
	condition := metav1.Condition{
		Type:               slurmv1alpha1.ConditionNodeSetEphemeralModeApplied,
		Status:             metav1.ConditionFalse,
		ObservedGeneration: nodeSet.Generation,
		Reason:             "StaticModeApplied",
		Message:            "Static nodes mode is applied",
	}
	if nodeSet.Spec.EphemeralNodes != nil && *nodeSet.Spec.EphemeralNodes {
		condition.Status = metav1.ConditionTrue
		condition.Reason = "EphemeralModeApplied"
		condition.Message = "Ephemeral nodes mode is applied"
	}

	return r.patchStatus(ctx, nodeSet, func(status *slurmv1alpha1.NodeSetStatus) bool {
		return meta.SetStatusCondition(&status.Conditions, condition)
	})
}

// reportIgnoredJailSubMounts sets the [slurmv1alpha1.ConditionNodeSetMountsIgnored] condition. It logs and records
// warning events only when the condition changes, not on every reconciliation.
func (r *NodeSetReconciler) reportIgnoredJailSubMounts(
	ctx context.Context,
	nodeSet *slurmv1alpha1.NodeSet,
	ignoredSubMounts []slurmv1alpha1.NodeVolumeMount,
) error {
	condition := metav1.Condition{
		Type:    slurmv1alpha1.ConditionNodeSetMountsIgnored,
		Status:  metav1.ConditionFalse,
		Reason:  "NoMountsIgnored",
		Message: "All jail sub-mounts are rendered",
	}
	var messages []string
	for _, subMount := range ignoredSubMounts {
		messages = append(messages, fmt.Sprintf(
			"Ignored jail sub-mount %q at %s: Soperator already mounts a memory-backed volume there",
			subMount.Name, subMount.MountPath,
		))
	}
	if len(messages) > 0 {
		condition.Status = metav1.ConditionTrue
		condition.Reason = reasonMountIgnored
		condition.Message = strings.Join(messages, "; ")
	}

	var changed bool
	if err := r.patchStatus(ctx, nodeSet, func(status *slurmv1alpha1.NodeSetStatus) bool {
		changed = status.SetCondition(condition)
		return changed
	}); err != nil {
		return err
	}
	if !changed {
		return nil
	}

	for i, subMount := range ignoredSubMounts {
		log.FromContext(ctx).Info("Ignoring jail sub-mount at the Soperator in-memory volume path",
			"name", subMount.Name,
			"mountPath", subMount.MountPath,
		)
		r.Recorder.Event(nodeSet, corev1.EventTypeWarning, reasonMountIgnored, messages[i])
	}
	return nil
}

// executeReconciliation reconciles all resources necessary for deploying Slurm NodeSet workers
func (r NodeSetReconciler) executeReconciliation(
	ctx context.Context,
	nodeSet *slurmv1alpha1.NodeSet,
	nodeSetValues *values.SlurmNodeSet,
	cluster *slurmv1.SlurmCluster,
	clusterWithGPU bool,
) error {
	// Install protection before creating workers or enabling Slurm-aware updates.
	if err := r.reconcilePodDisruptionBudget(ctx, nodeSet, nodeSetValues); err != nil {
		return err
	}
	steps := []utils.MultiStepExecutionStep{
		{
			Name: "Security limits ConfigMap",
			Func: func(stepCtx context.Context) error {
				stepLogger := log.FromContext(stepCtx)
				stepLogger.V(1).Info("Reconciling")

				desired := common.RenderConfigMapSecurityLimitsForNodeSet(nodeSetValues)
				stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
				stepLogger.V(1).Info("Rendered")

				if err := r.ConfigMap.Reconcile(stepCtx, nodeSet, &desired); err != nil {
					stepLogger.Error(err, "Failed to reconcile")
					return fmt.Errorf("reconciling worker security limits configmap: %w", err)
				}
				stepLogger.V(1).Info("Reconciled")

				return nil
			},
		},

		{
			Name: "Default worker ConfigMaps",
			Func: func(stepCtx context.Context) error {
				stepLogger := log.FromContext(stepCtx)
				stepLogger.V(1).Info("Reconciling")

				namePrefix := resourcegetter.ResolvePodNamePrefix(cluster.Name, cluster.Spec.PodNamePrefix)
				clusterValues, err := values.BuildSlurmClusterFrom(stepCtx, cluster, namePrefix)
				if err != nil {
					stepLogger.Error(err, "Failed to build cluster values")
					return fmt.Errorf("building cluster values: %w", err)
				}

				if nodeSetValues.SSHDConfigMapDefault {
					desired := worker.RenderConfigMapSSHDConfigs(clusterValues, consts.ComponentTypeWorker)
					if err := r.ConfigMap.Reconcile(stepCtx, cluster, &desired); err != nil {
						stepLogger.Error(err, "Failed to reconcile default sshd ConfigMap")
						return fmt.Errorf("reconciling default worker sshd ConfigMap: %w", err)
					}
				}

				// Keep the projected files present even while adoption is disabled so policy
				// changes do not require changing or restarting the worker pods.
				desired := worker.RenderConfigMapPAMSlurmAdopt(clusterValues)
				if err := r.ConfigMap.Reconcile(stepCtx, cluster, &desired); err != nil {
					stepLogger.Error(err, "Failed to reconcile pam_slurm_adopt ConfigMap")
					return fmt.Errorf("reconciling worker pam_slurm_adopt ConfigMap: %w", err)
				}

				stepLogger.V(1).Info("Reconciled")
				return nil
			},
		},
		{
			Name: "Slurm NodeSet ServiceAccount",
			Func: func(stepCtx context.Context) error {
				stepLogger := log.FromContext(stepCtx)
				stepLogger.V(1).Info("Reconciling")

				desired := worker.RenderServiceAccount(nodeSet.Namespace, cluster.Name, nodeSet.Name)
				stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
				stepLogger.V(1).Info("Rendered")

				if err := r.ServiceAccount.Reconcile(stepCtx, nodeSet, desired); err != nil {
					stepLogger.Error(err, "Failed to reconcile")
					return fmt.Errorf("reconciling NodeSet ServiceAccount: %w", err)
				}
				stepLogger.V(1).Info("Reconciled")

				return nil
			},
		},
		{
			Name: "Slurm NodeSet Role",
			Func: func(stepCtx context.Context) error {
				stepLogger := log.FromContext(stepCtx)
				stepLogger.V(1).Info("Reconciling")

				desired := worker.RenderRole(nodeSet.Namespace, cluster.Name, nodeSetValues)
				stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
				stepLogger.V(1).Info("Rendered")

				if err := r.Role.Reconcile(stepCtx, nodeSet, desired); err != nil {
					stepLogger.Error(err, "Failed to reconcile")
					return fmt.Errorf("reconciling NodeSet Role: %w", err)
				}
				stepLogger.V(1).Info("Reconciled")

				return nil
			},
		},
		{
			Name: "Slurm NodeSet RoleBinding",
			Func: func(stepCtx context.Context) error {
				stepLogger := log.FromContext(stepCtx)
				stepLogger.V(1).Info("Reconciling")

				desired := worker.RenderRoleBinding(nodeSet.Namespace, cluster.Name, nodeSet.Name)
				stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
				stepLogger.V(1).Info("Rendered")

				if err := r.RoleBinding.Reconcile(stepCtx, nodeSet, desired); err != nil {
					stepLogger.Error(err, "Failed to reconcile")
					return fmt.Errorf("reconciling NodeSet RoleBinding: %w", err)
				}
				stepLogger.V(1).Info("Reconciled")

				return nil
			},
		},
		{
			Name: "Worker sssd.conf Secret",
			Func: func(stepCtx context.Context) error {
				stepLogger := log.FromContext(stepCtx)
				stepLogger.V(1).Info("Reconciling")

				if nodeSetValues.ContainerSSSD == nil {
					stepLogger.V(1).Info("SSSD container is not configured, skipping")
					return nil
				}
				if !nodeSetValues.IsSSSDSecretDefault {
					stepLogger.V(1).Info("Use SSSD Secret from reference")
					return nil
				}

				desired := common.RenderSecretDefaultSSSDConf(
					nodeSet.Namespace,
					cluster.Name,
					nodeSetValues.SSSDConfSecretName,
					consts.ComponentTypeNodeSet,
				)
				stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
				stepLogger.V(1).Info("Rendered")

				if err := r.Secret.Reconcile(stepCtx, nodeSet, &desired); err != nil {
					stepLogger.Error(err, "Failed to reconcile")
					return fmt.Errorf("reconciling worker sssd Secret: %w", err)
				}
				stepLogger.V(1).Info("Reconciled")

				return nil
			},
		},

		{
			Name: "Umbrella worker Service",
			Func: func(stepCtx context.Context) error {
				stepLogger := log.FromContext(stepCtx)
				stepLogger.V(1).Info("Reconciling")

				desired := worker.RenderNodeSetUmbrellaService(nodeSetValues)
				stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
				stepLogger.V(1).Info("Rendered")

				// Cluster has to be the owner of the umbrella service, as it should not be deleted by deleting one of node sets
				if err := r.Service.Reconcile(stepCtx, cluster, &desired, nil); err != nil {
					stepLogger.Error(err, "Failed to reconcile")
					return fmt.Errorf("reconciling umbrella worker Service: %w", err)
				}
				stepLogger.V(1).Info("Reconciled")

				return nil
			},
		},

		{
			Name: "Nodeset worker Service",
			Func: func(stepCtx context.Context) error {
				stepLogger := log.FromContext(stepCtx)
				stepLogger.V(1).Info("Reconciling")

				desired := worker.RenderNodeSetService(nodeSetValues)
				stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
				stepLogger.V(1).Info("Rendered")

				if err := r.Service.Reconcile(stepCtx, nodeSet, &desired, nil); err != nil {
					stepLogger.Error(err, "Failed to reconcile")
					return fmt.Errorf("reconciling worker Service: %w", err)
				}
				stepLogger.V(1).Info("Reconciled")

				return nil
			},
		},

		{
			Name: "Worker StatefulSet",
			Func: func(stepCtx context.Context) error {
				stepLogger := log.FromContext(stepCtx)
				stepLogger.V(1).Info("Reconciling")

				secrets := values.BuildSecretsFrom(&cluster.Spec.Secrets)
				if cluster.Spec.Secrets.SshdKeysName == "" {
					stepLogger.V(1).Info("SshdKeysName is empty. Using default name")
					secrets.SshdKeysName = naming.BuildSecretSSHDKeysName(cluster.Name)
				}

				// The same condition the topology controller renders on: waiting for a topology
				// config the operator never writes would time out every worker init container.
				topologyEnabled := cluster.Spec.Topology != nil &&
					len(cluster.Spec.Topology.Topologies) > 0

				ignoredSubMounts := worker.DropInMemoryJailSubMounts(nodeSetValues)
				if err := r.reportIgnoredJailSubMounts(stepCtx, nodeSet, ignoredSubMounts); err != nil {
					return fmt.Errorf("reporting ignored jail sub-mounts: %w", err)
				}

				desired, err := worker.RenderNodeSetStatefulSet(
					nodeSetValues,
					&secrets,
					clusterWithGPU,
					topologyEnabled,
				)
				if err != nil {
					stepLogger.Error(err, "Failed to render")
					return fmt.Errorf("rendering worker StatefulSet: %w", err)
				}
				stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
				stepLogger.V(1).Info("Rendered")

				deps, err := r.getWorkersStatefulSetDependencies(stepCtx, nodeSetValues, cluster)
				if err != nil {
					stepLogger.Error(err, "Failed to retrieve dependencies")
					return fmt.Errorf("retrieving dependencies for worker StatefulSet: %w", err)
				}
				stepLogger.V(1).Info("Retrieved dependencies")

				if err = r.AdvancedStatefulSet.Reconcile(stepCtx, nodeSet, &desired, deps...); err != nil {
					stepLogger.Error(err, "Failed to reconcile")
					return fmt.Errorf("reconciling worker StatefulSet: %w", err)
				}
				stepLogger.V(1).Info("Reconciled")

				return nil
			},
		},
	}

	logger := log.FromContext(ctx)
	if err := utils.ExecuteMultiStep(ctx,
		"Reconciliation of Slurm NodeSet resources",
		utils.MultiStepExecutionStrategyCollectErrors,
		steps...,
	); err != nil {
		logger.Error(err, "Failed to reconcile resources")
		return fmt.Errorf("reconciling Slurm NodeSet resources: %w", err)
	}

	logger.Info("Reconciled resources")
	return nil
}

func (r NodeSetReconciler) validateResources(
	ctx context.Context,
	nodeSet *slurmv1alpha1.NodeSet,
	nodeSetValues *values.SlurmNodeSet,
) (ctrl.Result, error) {
	const requeueDuration = 10 * time.Second
	var (
		res = ctrl.Result{}
	)

	logger := log.FromContext(ctx)

	existing := &kruisev1b1.StatefulSet{}
	err := r.Get(
		ctx,
		types.NamespacedName{
			Namespace: nodeSetValues.ParentalCluster.Namespace,
			Name:      nodeSetValues.StatefulSet.Name,
		},
		existing,
	)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{RequeueAfter: requeueDuration}, nil
		}
		logger.Error(err, "Failed to get StatefulSet")
		return res, fmt.Errorf("getting StatefulSet: %w", err)
	}

	if err = r.patchStatus(ctx, nodeSet, func(status *slurmv1alpha1.NodeSetStatus) bool {
		var (
			changesInStatus     = false
			changesInConditions = false
		)

		if status.Replicas != existing.Status.AvailableReplicas {
			status.Replicas = existing.Status.AvailableReplicas
			changesInStatus = true
		}

		var (
			condition metav1.Condition
			expected  = expectedReplicas(nodeSetValues)
		)
		if existing.Status.AvailableReplicas == expected {
			condition = metav1.Condition{
				Type:    slurmv1alpha1.ConditionNodeSetPodsReady,
				Status:  metav1.ConditionTrue,
				Reason:  "NodeSetReady",
				Message: fmt.Sprintf("All %d worker pods are available", expected),
			}
		} else {
			condition = metav1.Condition{
				Type:   slurmv1alpha1.ConditionNodeSetPodsReady,
				Status: metav1.ConditionFalse,
				Message: fmt.Sprintf("%d of %d worker pods are available",
					existing.Status.AvailableReplicas, expected),
				Reason: "NodeSetNotReady",
			}
			res.RequeueAfter += requeueDuration
		}
		changesInConditions = status.SetCondition(condition)

		return changesInStatus || changesInConditions
	}); err != nil {
		logger.Error(err, "Failed to update status for Replicas")
		return res, fmt.Errorf("updating .Status: %w", err)
	}

	return res, nil
}

// expectedReplicas returns the number of worker pods the StatefulSet is supposed to run.
// For ephemeral NodeSets that is the number of active ordinals — spec.replicas only bounds the
// Slurm node range rendered into slurm.conf, so comparing against it would keep PodsReady False
// forever whenever fewer than all ordinals are powered on.
func expectedReplicas(nodeSet *values.SlurmNodeSet) int32 {
	if nodeSet.EphemeralNodes != nil && *nodeSet.EphemeralNodes {
		return int32(len(nodeSet.ActiveNodes))
	}
	return nodeSet.StatefulSet.Replicas
}

func (r NodeSetReconciler) getWorkersStatefulSetDependencies(
	ctx context.Context,
	nodeSet *values.SlurmNodeSet,
	cluster *slurmv1.SlurmCluster,
) ([]metav1.Object, error) {
	var res []metav1.Object

	mungeKeySecret := &corev1.Secret{}
	if err := r.Get(
		ctx,
		types.NamespacedName{
			Namespace: nodeSet.ParentalCluster.Namespace,
			Name:      naming.BuildSecretMungeKeyName(nodeSet.ParentalCluster.Name),
		},
		mungeKeySecret,
	); err != nil {
		return []metav1.Object{}, err
	}
	res = append(res, mungeKeySecret)

	if cluster.Spec.SlurmNodes.Accounting.Enabled {
		slurmdbdSecret := &corev1.Secret{}
		if err := r.Get(
			ctx,
			types.NamespacedName{
				Namespace: nodeSet.ParentalCluster.Namespace,
				Name:      naming.BuildSecretSlurmdbdConfigsName(nodeSet.ParentalCluster.Name),
			},
			slurmdbdSecret,
		); err != nil {
			return []metav1.Object{}, err
		}
		res = append(res, slurmdbdSecret)
	}

	if nodeSet.SupervisorDConfigMapName != "" {
		superviserdConfigMap := &corev1.ConfigMap{}
		err := r.Get(
			ctx,
			types.NamespacedName{
				Namespace: nodeSet.ParentalCluster.Namespace,
				Name:      nodeSet.SupervisorDConfigMapName,
			},
			superviserdConfigMap,
		)
		if err != nil {
			return []metav1.Object{}, err
		}
		res = append(res, superviserdConfigMap)
	}

	if nodeSet.SSHDConfigMapName != "" {
		sshdConfigMap := &corev1.ConfigMap{}
		err := r.Get(
			ctx,
			types.NamespacedName{
				Namespace: nodeSet.ParentalCluster.Namespace,
				Name:      nodeSet.SSHDConfigMapName,
			},
			sshdConfigMap,
		)
		if err != nil {
			return []metav1.Object{}, err
		}
		res = append(res, sshdConfigMap)
	}
	// The PAM ConfigMap is intentionally not a versioned dependency. Its directory
	// mount receives kubelet updates; versioning it would restart workers on edits.

	return res, nil
}

// reconcileNodeSetPowerState ensures the NodeSetPowerState CR exists for this NodeSet
// and returns the list of active node ordinals from it.
func (r *NodeSetReconciler) reconcileNodeSetPowerState(
	ctx context.Context,
	nodeSet *slurmv1alpha1.NodeSet,
) (*slurmv1alpha1.NodeSetPowerState, error) {
	logger := log.FromContext(ctx)

	powerStateName := nodeSet.Name

	existing := &slurmv1alpha1.NodeSetPowerState{}
	err := r.Get(ctx, types.NamespacedName{
		Namespace: nodeSet.Namespace,
		Name:      powerStateName,
	}, existing)

	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("getting NodeSetPowerState: %w", err)
	}

	desired := &slurmv1alpha1.NodeSetPowerState{
		ObjectMeta: metav1.ObjectMeta{
			Name:      powerStateName,
			Namespace: nodeSet.Namespace,
			Labels: map[string]string{
				consts.LabelNodeSetKey: nodeSet.Name,
			},
		},
		Spec: slurmv1alpha1.NodeSetPowerStateSpec{
			NodeSetRef: nodeSet.Name,
		},
	}

	if apierrors.IsNotFound(err) {
		logger.V(1).Info("NodeSetPowerState not found, it will be created")
		desired.Spec.ActiveNodes = buildActiveNodesForNewPowerState(nodeSet)
	}

	if err := r.NodeSetPowerState.Reconcile(ctx, nodeSet, desired); err != nil {
		return nil, fmt.Errorf("reconciling NodeSetPowerState: %w", err)
	}

	if err := r.Get(ctx, types.NamespacedName{
		Namespace: nodeSet.Namespace,
		Name:      powerStateName,
	}, existing); err != nil {
		return nil, fmt.Errorf("getting NodeSetPowerState after reconcile: %w", err)
	}

	// Update status subresource so printer columns (ACTIVE, READY) are populated.
	{
		patch := client.MergeFrom(existing.DeepCopy())
		activeCount := int32(len(existing.Spec.ActiveNodes))
		needsPatch := false

		if existing.Status.ActiveCount != activeCount {
			existing.Status.ActiveCount = activeCount
			needsPatch = true
		}

		readyCondition := metav1.Condition{
			Type:    slurmv1alpha1.ConditionNodeSetPowerStateReady,
			Status:  metav1.ConditionTrue,
			Reason:  "ActiveNodesReconciled",
			Message: fmt.Sprintf("%d active nodes reconciled", activeCount),
		}
		if meta.FindStatusCondition(existing.Status.Conditions, slurmv1alpha1.ConditionNodeSetPowerStateReady) == nil ||
			meta.FindStatusCondition(existing.Status.Conditions, slurmv1alpha1.ConditionNodeSetPowerStateReady).Status != readyCondition.Status {
			meta.SetStatusCondition(&existing.Status.Conditions, readyCondition)
			needsPatch = true
		}

		if needsPatch {
			if err := r.Status().Patch(ctx, existing, patch); err != nil {
				return nil, fmt.Errorf("patching NodeSetPowerState status: %w", err)
			}
		}
	}

	logger.V(1).Info("NodeSetPowerState reconciled",
		"name", powerStateName,
		"activeNodes", existing.Spec.ActiveNodes,
	)

	return existing, nil
}

func buildActiveNodesForNewPowerState(nodeSet *slurmv1alpha1.NodeSet) []int32 {
	activeCount := nodeSet.Spec.InitialNumberEphemeralNodes
	appliedMode := meta.FindStatusCondition(
		nodeSet.Status.Conditions,
		slurmv1alpha1.ConditionNodeSetEphemeralModeApplied,
	)

	// On a static-to-ephemeral transition, activate all spec replicas instead of applying the initial ephemeral count
	if appliedMode != nil && appliedMode.Status == metav1.ConditionFalse {
		activeCount = nodeSet.Spec.Replicas
	}

	activeNodes := make([]int32, activeCount)
	for i := int32(0); i < activeCount; i++ {
		activeNodes[i] = i
	}
	return activeNodes
}
