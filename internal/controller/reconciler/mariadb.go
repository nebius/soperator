package reconciler

import (
	"context"
	"fmt"

	mariadbv1alpha1 "github.com/mariadb-operator/mariadb-operator/v26/api/v1alpha1"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/internal/logfield"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

const mariaDbImageChangedReason = "MariaDBImageChanged"

var mariaDbImageChanges = prometheus.NewCounter(prometheus.CounterOpts{
	Namespace: "soperator",
	Subsystem: "mariadb",
	Name:      "image_changes_total",
	Help:      "Number of MariaDB server image changes that Soperator applied to MariaDB resources.",
})

func init() {
	metrics.Registry.MustRegister(mariaDbImageChanges)
}

type MariaDbReconciler struct {
	*Reconciler
}

var (
	_ patcher = &MariaDbReconciler{}
)

func NewMariaDbReconciler(r *Reconciler) *MariaDbReconciler {
	return &MariaDbReconciler{
		Reconciler: r,
	}
}

func (r *MariaDbReconciler) Reconcile(
	ctx context.Context,
	cluster *slurmv1.SlurmCluster,
	desired *mariadbv1alpha1.MariaDB,
	name *string,
	deps ...metav1.Object,
) error {
	logger := log.FromContext(ctx)
	if desired == nil {
		// If desired is nil, delete the MariaDb
		if name == nil {
			logger.V(1).Info("MariaDb is not needed, skipping deletion")
			return nil
		}
		logger.V(1).Info("Deleting MariaDb, because MariaDb is not needed")
		return r.deleteIfOwnedByController(ctx, cluster, cluster.Namespace, *name)
	}
	r.recordImageChange(ctx, cluster, desired)
	if err := r.reconcile(ctx, cluster, desired, r.patch, deps...); err != nil {
		logger.V(1).
			WithValues(logfield.ResourceKV(desired)...).
			Error(err, "Failed to reconcile MariaDb ")
		return fmt.Errorf("reconciling MariaDb: %w", err)
	}
	return nil
}

// recordImageChange reports a MariaDB server image change, because it restarts the accounting database.
func (r *MariaDbReconciler) recordImageChange(
	ctx context.Context,
	cluster *slurmv1.SlurmCluster,
	desired *mariadbv1alpha1.MariaDB,
) {
	existing, err := r.getMariaDb(ctx, desired.Namespace, desired.Name)
	if err != nil || existing.Spec.Image == "" || existing.Spec.Image == desired.Spec.Image {
		return
	}

	log.FromContext(ctx).Info("Changing MariaDB image", "from", existing.Spec.Image, "to", desired.Spec.Image)
	mariaDbImageChanges.Inc()
	if r.Recorder != nil {
		r.Recorder.Eventf(cluster, corev1.EventTypeNormal, mariaDbImageChangedReason,
			"MariaDB %s image changes from %s to %s", desired.Name, existing.Spec.Image, desired.Spec.Image)
	}
}

func (r *MariaDbReconciler) deleteIfOwnedByController(
	ctx context.Context,
	cluster *slurmv1.SlurmCluster,
	namespace,
	name string,
) error {
	logger := log.FromContext(ctx)
	mariaDb, err := r.getMariaDb(ctx, namespace, name)
	if apierrors.IsNotFound(err) {
		logger.V(1).Info("MariaDb is not found, skipping deletion")
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting MariaDb: %w", err)
	}

	if !metav1.IsControlledBy(mariaDb, cluster) {
		logger.V(1).Info("MariaDb is not owned by controller, skipping deletion")
		return nil
	}

	return r.Client.Delete(ctx, mariaDb)
}

func (r *MariaDbReconciler) getMariaDb(ctx context.Context, namespace, name string) (*mariadbv1alpha1.MariaDB, error) {
	mariaDb := &mariadbv1alpha1.MariaDB{}
	err := r.Client.Get(ctx, client.ObjectKey{
		Namespace: namespace,
		Name:      name,
	}, mariaDb)
	return mariaDb, err
}

func (r *MariaDbReconciler) patch(existing, desired client.Object) (client.Patch, error) {
	patchImpl := func(dst, src *mariadbv1alpha1.MariaDB) client.Patch {
		res := client.MergeFrom(dst.DeepCopy())
		dst.Spec.Image = src.Spec.Image
		dst.Spec.Replicas = src.Spec.Replicas
		dst.Spec.Port = src.Spec.Port
		dst.Spec.PasswordSecretKeyRef = src.Spec.PasswordSecretKeyRef
		dst.Spec.RootEmptyPassword = src.Spec.RootEmptyPassword
		dst.Spec.Service = src.Spec.Service
		dst.Spec.Tolerations = src.Spec.Tolerations
		dst.Spec.NodeSelector = src.Spec.NodeSelector
		dst.Spec.Resources = src.Spec.Resources
		dst.Spec.SecurityContext = src.Spec.SecurityContext
		dst.Spec.PodSecurityContext = src.Spec.PodSecurityContext
		dst.Spec.Storage.VolumeClaimTemplate = src.Spec.Storage.VolumeClaimTemplate
		dst.Spec.Storage.Size = src.Spec.Storage.Size
		dst.Spec.MyCnf = src.Spec.MyCnf
		// The update type and its parameters stay as the mariadb-operator defaulted them.
		dst.Spec.UpdateStrategy.AutoUpdateDataPlane = src.Spec.UpdateStrategy.AutoUpdateDataPlane
		dst.Spec.UpdateStrategy.MariaDBAutoUpgradeEnabled = src.Spec.UpdateStrategy.MariaDBAutoUpgradeEnabled

		return res
	}
	return patchImpl(existing.(*mariadbv1alpha1.MariaDB), desired.(*mariadbv1alpha1.MariaDB)), nil
}
