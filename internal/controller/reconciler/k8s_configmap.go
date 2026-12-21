package reconciler

import (
	"context"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"nebius.ai/slurm-operator/internal/logfield"
)

type ConfigMapReconciler struct {
	*Reconciler
}

var (
	_ patcher = &ConfigMapReconciler{}
)

func NewConfigMapReconciler(r *Reconciler) *ConfigMapReconciler {
	return &ConfigMapReconciler{
		Reconciler: r,
	}
}

func (r *ConfigMapReconciler) Reconcile(
	ctx context.Context,
	owner client.Object,
	desired *corev1.ConfigMap,
	deps ...metav1.Object,
) error {
	if err := r.reconcile(ctx, owner, desired, r.patch, deps...); err != nil {
		log.FromContext(ctx).
			WithValues(logfield.ResourceKV(desired)...).
			Error(err, "Failed to reconcile ConfigMap")
		return fmt.Errorf("reconciling ConfigMap: %w", err)
	}
	return nil
}

func (r *ConfigMapReconciler) patch(existing, desired client.Object) (client.Patch, error) {
	patchImpl := func(dst, src *corev1.ConfigMap) client.Patch {
		res := client.MergeFrom(dst.DeepCopy())

		// Use semantic deep equal to avoid unnecessary updates when ConfigMap data is identical
		// but Go map iteration order differs (which would cause different serialization)
		if !equality.Semantic.DeepEqual(dst.Data, src.Data) {
			dst.Data = src.Data
		}

		if dst.Labels == nil {
			dst.Labels = make(map[string]string)
		}
		maps.Copy(dst.Labels, src.Labels)

		// Annotations travel in the same patch as the data: a reconfigure key must never be stored
		// without the content it was computed for.
		if len(src.Annotations) > 0 {
			if dst.Annotations == nil {
				dst.Annotations = make(map[string]string, len(src.Annotations))
			}
			maps.Copy(dst.Annotations, src.Annotations)
		}

		return res
	}
	return patchImpl(existing.(*corev1.ConfigMap), desired.(*corev1.ConfigMap)), nil
}
