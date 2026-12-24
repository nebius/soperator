package clustercontroller

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/logfield"
	"nebius.ai/slurm-operator/internal/naming"
	"nebius.ai/slurm-operator/internal/render/common"
	"nebius.ai/slurm-operator/internal/render/rest"
	"nebius.ai/slurm-operator/internal/render/worker"
	"nebius.ai/slurm-operator/internal/utils"
	"nebius.ai/slurm-operator/internal/utils/resourcegetter"
	"nebius.ai/slurm-operator/internal/values"
)

// ReconcileCommon reconciles all common resources for Slurm cluster
func (r SlurmClusterReconciler) ReconcileCommon(
	ctx context.Context,
	cluster *slurmv1.SlurmCluster,
	clusterValues *values.SlurmCluster,
) error {
	logger := log.FromContext(ctx)

	reconcileCommonImpl := func() error {
		return utils.ExecuteMultiStep(ctx,
			"Reconciliation of common resources",
			utils.MultiStepExecutionStrategyCollectErrors,
			utils.MultiStepExecutionStep{
				Name: "Slurm JWT secret key for REST API",
				Func: func(stepCtx context.Context) error {
					stepLogger := log.FromContext(stepCtx)
					stepLogger.V(1).Info("Reconciling")

					desired := corev1.Secret{}
					if getErr := r.Get(
						stepCtx,
						types.NamespacedName{
							Namespace: clusterValues.Namespace,
							Name:      naming.BuildSecretSlurmRESTSecretName(clusterValues.Name),
						},
						&desired,
					); getErr != nil {
						if !apierrors.IsNotFound(getErr) {
							return fmt.Errorf("getting REST JWT Key Secret: %w", getErr)
						}

						renderedDesired, err := rest.RenderSecret(clusterValues.Namespace, clusterValues.Name)
						if err != nil {
							return fmt.Errorf("rendering REST JWT secret key: %w", err)
						}
						desired = *renderedDesired.DeepCopy()
						stepLogger.V(1).Info("Rendered")
					}
					stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)

					if err := r.Secret.Reconcile(stepCtx, cluster, &desired); err != nil {
						return fmt.Errorf("reconciling REST JWT secret key: %w", err)
					}
					stepLogger.V(1).Info("Reconciled")

					return nil
				},
			},
			utils.MultiStepExecutionStep{
				Name: "Slurm configs ConfigMap",
				Func: func(stepCtx context.Context) error {
					stepLogger := log.FromContext(stepCtx)
					stepLogger.V(1).Info("Reconciling")

					namespaceConfigErr := r.loadCustomNamespaceConfig(stepCtx, cluster, clusterValues)

					nodeSets, err := resourcegetter.ListNodeSetsByClusterRef(
						stepCtx,
						r.Client,
						types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name},
					)
					if err != nil {
						return err
					}
					clusterValues.NodeSets = nodeSets

					desired := common.RenderConfigMapSlurmConfigs(clusterValues)
					stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
					stepLogger.V(1).Info("Rendered")

					if err := r.ConfigMap.Reconcile(stepCtx, cluster, &desired); err != nil {
						return errors.Join(namespaceConfigErr, fmt.Errorf("reconciling ConfigMap with Slurm configs: %w", err))
					}
					stepLogger.V(1).Info("Reconciled")

					return errors.Join(namespaceConfigErr, r.reportNodeSetRefs(stepCtx, cluster, clusterValues))
				},
			},
			utils.MultiStepExecutionStep{
				Name: "Slurm configs JailedConfigs",
				Func: func(stepCtx context.Context) error {
					stepLogger := log.FromContext(stepCtx)
					stepLogger.V(1).Info("Reconciling")

					desired := common.RenderJailedConfigSlurmConfigs(clusterValues)
					stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
					stepLogger.V(1).Info("Rendered")

					if err := r.JailedConfig.Reconcile(stepCtx, cluster, &desired); err != nil {
						return fmt.Errorf("reconciling JailedConfig with Slurm configs: %w", err)
					}
					stepLogger.V(1).Info("Reconciled")

					return nil
				},
			},
			utils.MultiStepExecutionStep{
				Name: "Slurm namespace JailedConfig",
				Func: func(stepCtx context.Context) error {
					return r.reconcileNamespaceConfig(stepCtx, cluster, clusterValues)
				},
			},
			utils.MultiStepExecutionStep{
				Name: "Munge key Secret",
				Func: func(stepCtx context.Context) error {
					stepLogger := log.FromContext(stepCtx)
					stepLogger.V(1).Info("Reconciling")

					desired := corev1.Secret{}
					if getErr := r.Get(
						stepCtx,
						types.NamespacedName{
							Namespace: clusterValues.Namespace,
							Name:      naming.BuildSecretMungeKeyName(clusterValues.Name),
						},
						&desired,
					); getErr != nil {
						if !apierrors.IsNotFound(getErr) {
							return fmt.Errorf("getting Munge Key Secret: %w", getErr)
						}

						renderedDesired, err := common.RenderMungeKeySecret(clusterValues.Name, clusterValues.Namespace)
						if err != nil {
							return fmt.Errorf("rendering Munge Key Secret: %w", err)
						}
						desired = *renderedDesired.DeepCopy()
						stepLogger.V(1).Info("Rendered")
					}
					stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)

					if err := r.Secret.Reconcile(stepCtx, cluster, &desired); err != nil {
						return fmt.Errorf("reconciling Munge Key Secret: %w", err)
					}
					stepLogger.V(1).Info("Reconciled")

					return nil
				},
			},
			utils.MultiStepExecutionStep{
				Name: "Slurm Worker sysctl ConfigMap",
				Func: func(stepCtx context.Context) error {
					stepLogger := log.FromContext(stepCtx)
					stepLogger.V(1).Info("Reconciling")

					desired := worker.RenderConfigMapSysctl(clusterValues)
					stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)
					stepLogger.V(1).Info("Rendered")

					if err := r.ConfigMap.Reconcile(stepCtx, cluster, &desired); err != nil {
						stepLogger.Error(err, "Failed to reconcile")
						return fmt.Errorf("reconciling worker Sysctl ConfigMap: %w", err)
					}
					stepLogger.V(1).Info("Reconciled")

					return nil
				},
			},
			utils.MultiStepExecutionStep{
				Name: "Slurm Worker sshd keys Secret",
				Func: func(stepCtx context.Context) error {
					stepLogger := log.FromContext(stepCtx)
					stepLogger.V(1).Info("Reconciling")

					desired := corev1.Secret{}
					if getErr := r.Get(
						stepCtx,
						types.NamespacedName{
							Namespace: clusterValues.Namespace,
							Name:      clusterValues.Secrets.SshdKeysName,
						},
						&desired,
					); getErr != nil {
						if !apierrors.IsNotFound(getErr) {
							stepLogger.Error(getErr, "Failed to get")
							return fmt.Errorf("getting worker SSHDKeys Secrets: %w", getErr)
						}

						renderedDesired, err := common.RenderSSHDKeysSecret(
							clusterValues.Name,
							clusterValues.Namespace,
							clusterValues.Secrets.SshdKeysName,
							consts.ComponentTypeWorker,
						)
						if err != nil {
							stepLogger.Error(err, "Failed to render")
							return fmt.Errorf("rendering worker SSHDKeys Secrets: %w", err)
						}
						desired = *renderedDesired.DeepCopy()
						stepLogger.V(1).Info("Rendered")
					}
					stepLogger = stepLogger.WithValues(logfield.ResourceKV(&desired)...)

					if err := r.Secret.Reconcile(stepCtx, cluster, &desired); err != nil {
						stepLogger.Error(err, "Failed to reconcile")
						return fmt.Errorf("reconciling worker SSHDKeys Secrets: %w", err)
					}
					stepLogger.V(1).Info("Reconciled")

					return nil
				},
			},
		)
	}

	if err := reconcileCommonImpl(); err != nil {
		logger.Error(err, "Failed to reconcile common resources")
		return fmt.Errorf("reconciling common resources: %w", err)
	}
	logger.Info("Reconciled common resources")
	return nil
}

func (r SlurmClusterReconciler) reconcileNamespaceConfig(
	ctx context.Context,
	cluster *slurmv1.SlurmCluster,
	clusterValues *values.SlurmCluster,
) error {
	if clusterValues.NamespaceConfig.Enabled {
		if clusterValues.NamespaceConfig.ConfigMapName != "" && clusterValues.NamespaceConfig.CustomContent == nil {
			// Nothing was copied into the Slurm configs ConfigMap yet, so there is nothing to place;
			// loadCustomNamespaceConfig has reported why.
			return nil
		}
		desired := common.RenderJailedConfigNamespace(clusterValues)
		return r.JailedConfig.Reconcile(ctx, cluster, &desired)
	}

	existing := &slurmv1alpha1.JailedConfig{}
	key := types.NamespacedName{
		Name:      naming.BuildJailedConfigNamespaceName(cluster.Name),
		Namespace: cluster.Namespace,
	}
	if err := r.Get(ctx, key, existing); err != nil {
		if err = client.IgnoreNotFound(err); err != nil {
			return fmt.Errorf("get namespace JailedConfig: %w", err)
		}
		return nil
	}
	if !metav1.IsControlledBy(existing, cluster) {
		return nil
	}
	if err := client.IgnoreNotFound(r.Delete(ctx, existing, client.Preconditions{UID: &existing.UID, ResourceVersion: &existing.ResourceVersion})); err != nil {
		return fmt.Errorf("delete namespace JailedConfig: %w", err)
	}
	return nil
}

const (
	// The API server rejects conditions with a message longer than 32 KiB. Event messages are kept
	// much shorter to stay readable in `kubectl describe`.
	nodeSetRefsConditionMessageLimit = 32768
	nodeSetRefsEventMessageLimit     = 1024

	nodeSetRefsResolvedReason = "AllNodeSetRefsResolved"
	nodeSetRefsIgnoredReason  = "IgnoredNodeSetRefs"

	namespaceConfigMissingReason = "NamespaceConfigMissing"
)

// reportNodeSetRefs reflects in the cluster status the partition nodeSetRefs that rendering left
// out of slurm.conf, so that a partition silently losing its nodes is explained to the user.
func (r SlurmClusterReconciler) reportNodeSetRefs(
	ctx context.Context,
	cluster *slurmv1.SlurmCluster,
	clusterValues *values.SlurmCluster,
) error {
	condition := metav1.Condition{
		Type:    slurmv1.ConditionClusterNodeSetRefsResolved,
		Status:  metav1.ConditionTrue,
		Reason:  nodeSetRefsResolvedReason,
		Message: "All partition nodeSetRefs are rendered into slurm.conf",
	}

	if resolution := common.ResolveNodeSetRefs(clusterValues); !resolution.IsEmpty() {
		condition = metav1.Condition{
			Type:    slurmv1.ConditionClusterNodeSetRefsResolved,
			Status:  metav1.ConditionFalse,
			Reason:  nodeSetRefsIgnoredReason,
			Message: common.FormatIgnoredNodeSetRefs(resolution, nodeSetRefsConditionMessageLimit),
		}

		log.FromContext(ctx).Info("Ignored partition nodeSetRefs", "Reason", condition.Message)
		r.Recorder.Event(
			cluster,
			corev1.EventTypeWarning,
			nodeSetRefsIgnoredReason,
			common.FormatIgnoredNodeSetRefs(resolution, nodeSetRefsEventMessageLimit),
		)
	}

	return r.patchStatus(ctx, cluster, func(status *slurmv1.SlurmClusterStatus) bool {
		return status.SetCondition(condition)
	})
}

// loadCustomNamespaceConfig reads namespace.yaml from the ConfigMap the cluster references, to be
// copied into the Slurm configs ConfigMap. The copy reaches sconfigcontroller in one write together
// with the reconfigure key of the Slurm configs, so the key always matches the content.
//
// A missing ConfigMap or key does not stop the cluster reconciliation: the copy made before is kept,
// a warning event is recorded, and an edit of the referenced ConfigMap triggers another
// reconciliation. Only a failure to read from the API is returned.
func (r SlurmClusterReconciler) loadCustomNamespaceConfig(
	ctx context.Context,
	cluster *slurmv1.SlurmCluster,
	clusterValues *values.SlurmCluster,
) error {
	namespaceConfig := &clusterValues.NamespaceConfig
	if !namespaceConfig.Enabled || namespaceConfig.ConfigMapName == "" {
		return nil
	}

	var missing string
	source := &corev1.ConfigMap{}
	err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: namespaceConfig.ConfigMapName}, source)
	switch {
	case apierrors.IsNotFound(err):
		missing = fmt.Sprintf("ConfigMap %q of namespaceConfig.configMapRef is not found", namespaceConfig.ConfigMapName)
	case err != nil:
		return fmt.Errorf("get ConfigMap %q: %w", namespaceConfig.ConfigMapName, err)
	default:
		if content, ok := source.Data[consts.ConfigMapKeyNamespaceConfig]; ok {
			namespaceConfig.CustomContent = &content
			return nil
		}
		if content, ok := source.BinaryData[consts.ConfigMapKeyNamespaceConfig]; ok {
			namespaceConfig.CustomContent = new(string(content))
			return nil
		}
		missing = fmt.Sprintf("ConfigMap %q of namespaceConfig.configMapRef has no %s key",
			namespaceConfig.ConfigMapName, consts.ConfigMapKeyNamespaceConfig)
	}

	publishedName := naming.BuildConfigMapSlurmConfigsName(cluster.Name)
	published := &corev1.ConfigMap{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: publishedName}, published); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("get ConfigMap %q: %w", publishedName, err)
	}
	outcome := "namespace.yaml is not placed until it appears"
	if last, ok := published.Data[consts.ConfigMapKeyNamespaceConfig]; ok {
		namespaceConfig.CustomContent = &last
		outcome = "the last copy of namespace.yaml stays in place"
	}
	log.FromContext(ctx).Info("Namespace config is not available", "Reason", missing, "Outcome", outcome)
	r.Recorder.Event(cluster, corev1.EventTypeWarning, namespaceConfigMissingReason, missing+"; "+outcome)
	return nil
}
