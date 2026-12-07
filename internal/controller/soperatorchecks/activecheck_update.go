package soperatorchecks

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	render "nebius.ai/slurm-operator/internal/render/soperatorchecks"
)

func (r *ActiveCheckReconciler) reconcileUpdateRun(
	ctx context.Context,
	check *slurmv1alpha1.ActiveCheck,
	desired *batchv1.CronJob,
	initialJobCreated bool,
) (ctrl.Result, error) {
	jobSpec, err := json.Marshal(desired.Spec.JobTemplate.Spec)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("encode job specification: %w", err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(jobSpec))
	changed := hash != check.Status.JobSpecHash
	// A new check can report its initial Job before a retry records the baseline.
	enrollingExistingCheck := check.Generation > 1 && hasPriorRun(check)
	runOnUpdate := changed && !initialJobCreated && (check.Status.JobSpecHash != "" || enrollingExistingCheck) &&
		check.Spec.UpdateStrategy == slurmv1alpha1.ActiveCheckUpdateStrategyRunOnJobSpecChange

	if runOnUpdate {
		// Base the name on the recorded revision so retries reuse it even after unrelated spec edits.
		revision := sha256.Sum256(fmt.Appendf(nil, "%s/%d/%s/%s",
			check.UID, check.Status.ObservedGeneration, check.Status.JobSpecHash, hash))
		suffix := fmt.Sprintf("-update-%x", revision[:8])
		prefix := check.Name[:min(len(check.Name), 63-len(suffix))]
		jobName := strings.TrimRight(prefix, "-.") + suffix

		jobs := &batchv1.JobList{}
		if err := r.List(ctx, jobs, client.InNamespace(check.Namespace)); err != nil {
			return ctrl.Result{}, fmt.Errorf("list active check jobs: %w", err)
		}
		for i := range jobs.Items {
			job := &jobs.Items[i]
			if job.Name != jobName && job.Spec.Template.Annotations[consts.AnnotationActiveCheckName] == check.Name &&
				!isFinishedJob(job) {
				log.FromContext(ctx).Info("Waiting for ActiveCheck Job to finish before running update Job",
					"activeCheck", check.Name,
					"job", job.Name,
					"jobStatus", getK8sJobStatus(job),
				)
				return ctrl.Result{RequeueAfter: r.requeueAfter}, nil
			}
		}

		if _, err := r.createCheckJob(ctx, check, desired, jobName); err != nil {
			return ctrl.Result{}, fmt.Errorf("run job after update: %w", err)
		}
	}

	if changed || check.Status.ObservedGeneration != check.Generation {
		before := check.DeepCopy()
		check.Status.JobSpecHash = hash
		check.Status.ObservedGeneration = check.Generation
		if err := r.Status().Patch(ctx, check, client.MergeFrom(before)); err != nil {
			return ctrl.Result{}, fmt.Errorf("record active check revision: %w", err)
		}
	}

	return ctrl.Result{}, nil
}

func (r *ActiveCheckReconciler) createCheckJob(
	ctx context.Context,
	check *slurmv1alpha1.ActiveCheck,
	desired *batchv1.CronJob,
	name string,
) (bool, error) {
	jobKey := client.ObjectKey{Namespace: check.Namespace, Name: name}
	if err := r.Get(ctx, jobKey, &batchv1.Job{}); err == nil {
		return false, nil
	} else if !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("get job: %w", err)
	}

	cronJob := &batchv1.CronJob{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(desired), cronJob); err != nil {
		return false, fmt.Errorf("get reconciled cronjob: %w", err)
	}
	cronJob.APIVersion = batchv1.SchemeGroupVersion.String()
	cronJob.Kind = "CronJob"
	// The cached CronJob supplies the owner UID. The rendered template supplies the Job spec.
	cronJob.Spec.JobTemplate = desired.Spec.JobTemplate
	job := render.RenderK8sJob(check, cronJob)
	job.Name = name
	if err := r.Create(ctx, job); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return false, nil
		}
		return false, fmt.Errorf("create job: %w", err)
	}
	return true, nil
}

func isFinishedJob(job *batchv1.Job) bool {
	for _, condition := range job.Status.Conditions {
		if condition.Status == corev1.ConditionTrue &&
			(condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) {
			return true
		}
	}
	return false
}
