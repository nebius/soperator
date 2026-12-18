package soperatorchecks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	render "nebius.ai/slurm-operator/internal/render/soperatorchecks"
)

type activeCheckUpdateFixture struct {
	ctx    context.Context
	client client.Client
	scheme *runtime.Scheme
	key    types.NamespacedName
	r      *ActiveCheckReconciler
}

func newActiveCheckUpdateFixture(t *testing.T, runAfterCreation bool, funcs interceptor.Funcs) *activeCheckUpdateFixture {
	t.Helper()

	scheme := newTestScheme(t)
	key := types.NamespacedName{Namespace: "soperator", Name: "soperator-manage-jail-state"}
	check := &slurmv1alpha1.ActiveCheck{
		ObjectMeta: metav1.ObjectMeta{
			Name:       key.Name,
			Namespace:  key.Namespace,
			UID:        "check-uid",
			Generation: 1,
		},
		Spec: slurmv1alpha1.ActiveCheckSpec{
			Name:                key.Name,
			SlurmClusterRefName: "slurm",
			CheckType:           "k8sJob",
			RunAfterCreation:    ptr.To(runAfterCreation),
			UpdateStrategy:      slurmv1alpha1.ActiveCheckUpdateStrategyRunOnJobSpecChange,
			K8sJobSpec: slurmv1alpha1.K8sJobSpec{
				JobContainer: slurmv1alpha1.ContainerSpec{
					Image: "sansible:v1",
					Env:   []corev1.EnvVar{{Name: "OLD_OPTION", Value: "true"}},
				},
			},
		},
	}
	cluster := &slurmv1.SlurmCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "slurm", Namespace: key.Namespace, UID: "cluster-uid"},
		Status: slurmv1.SlurmClusterStatus{
			Phase: ptr.To(slurmv1.PhaseClusterAvailable),
		},
	}
	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(check, cluster).
		WithStatusSubresource(&slurmv1alpha1.ActiveCheck{}, &batchv1.Job{}).
		WithInterceptorFuncs(funcs).
		Build()
	f := &activeCheckUpdateFixture{
		ctx: context.Background(), client: k8sClient, scheme: scheme, key: key,
	}
	f.restart()
	return f
}

func (f *activeCheckUpdateFixture) restart() {
	f.r = NewActiveCheckController(f.client, f.scheme, record.NewFakeRecorder(20), time.Second)
}

func (f *activeCheckUpdateFixture) reconcile(t *testing.T) ctrl.Result {
	t.Helper()
	result, err := f.r.Reconcile(f.ctx, ctrl.Request{NamespacedName: f.key})
	require.NoError(t, err)
	return result
}

func (f *activeCheckUpdateFixture) check(t *testing.T) *slurmv1alpha1.ActiveCheck {
	t.Helper()
	var check slurmv1alpha1.ActiveCheck
	require.NoError(t, f.client.Get(f.ctx, f.key, &check))
	return &check
}

func (f *activeCheckUpdateFixture) update(t *testing.T, update func(*slurmv1alpha1.ActiveCheck)) {
	t.Helper()
	check := f.check(t)
	update(check)
	check.Generation++
	require.NoError(t, f.client.Update(f.ctx, check))
}

func (f *activeCheckUpdateFixture) jobs(t *testing.T) []batchv1.Job {
	t.Helper()
	var jobs batchv1.JobList
	require.NoError(t, f.client.List(f.ctx, &jobs, client.InNamespace(f.key.Namespace)))
	return jobs.Items
}

func (f *activeCheckUpdateFixture) finishJobs(t *testing.T, condition batchv1.JobConditionType) {
	t.Helper()
	for _, job := range f.jobs(t) {
		job.Status.Conditions = []batchv1.JobCondition{{Type: condition, Status: corev1.ConditionTrue}}
		require.NoError(t, f.client.Status().Update(f.ctx, &job))
	}
}

func TestActiveCheckUpdateStrategy_OnlyJobSpecChangesTrigger(t *testing.T) {
	tests := []struct {
		name    string
		update  func(*slurmv1alpha1.ActiveCheck)
		wantRun bool
	}{
		{
			name: "image change",
			update: func(check *slurmv1alpha1.ActiveCheck) {
				check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
			},
			wantRun: true,
		},
		{
			name: "removed environment variable",
			update: func(check *slurmv1alpha1.ActiveCheck) {
				check.Spec.K8sJobSpec.JobContainer.Env = nil
			},
			wantRun: true,
		},
		{
			name: "schedule suspend and history only",
			update: func(check *slurmv1alpha1.ActiveCheck) {
				check.Spec.Schedule = "*/5 * * * *"
				check.Spec.Suspend = ptr.To(false)
				check.Spec.SuccessfulJobsHistoryLimit = 5
				check.Spec.FailedJobsHistoryLimit = 7
			},
		},
		{
			name: "strategy disabled",
			update: func(check *slurmv1alpha1.ActiveCheck) {
				check.Spec.UpdateStrategy = slurmv1alpha1.ActiveCheckUpdateStrategyNone
				check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
			},
		},
		{
			name: "strategy omitted",
			update: func(check *slurmv1alpha1.ActiveCheck) {
				check.Spec.UpdateStrategy = ""
				check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{})
			f.reconcile(t)
			require.Empty(t, f.jobs(t))
			require.NotEmpty(t, f.check(t).Status.JobSpecHash)

			f.update(t, tt.update)
			f.reconcile(t)
			jobs := f.jobs(t)
			if !tt.wantRun {
				require.Empty(t, jobs)
				return
			}
			require.Len(t, jobs, 1)
			check := f.check(t)
			check.Spec.SetDefaults()
			desired, err := render.RenderK8sCronJob(check, nil)
			require.NoError(t, err)
			assert.Equal(t, desired.Spec.JobTemplate.Spec, jobs[0].Spec)
			assert.Equal(t, consts.ComponentTypeSoperatorChecks.String(), jobs[0].Labels[consts.LabelComponentKey])
			require.Len(t, jobs[0].OwnerReferences, 1)
			assert.Equal(t, f.key.Name, jobs[0].OwnerReferences[0].Name)
			assert.Equal(t, "CronJob", jobs[0].OwnerReferences[0].Kind)

			f.reconcile(t)
			assert.Len(t, f.jobs(t), 1)
		})
	}
}

func TestActiveCheckUpdateStrategy_InitialRunIsNotDuplicatedAfterCronJobDefaulting(t *testing.T) {
	f := newActiveCheckUpdateFixture(t, true, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if cronJob, ok := obj.(*batchv1.CronJob); ok {
				cronJob.Spec.JobTemplate.Spec.Template.Spec.DNSPolicy = corev1.DNSClusterFirst
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	f.reconcile(t)
	f.finishJobs(t, batchv1.JobComplete)
	f.reconcile(t)
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	assert.Equal(t, f.key.Name+"-initial-run", jobs[0].Name)
	assert.NotEmpty(t, f.check(t).Status.JobSpecHash)
}

func TestActiveCheckRunAfterCreation_DoesNotRecreateRecordedSlurmRun(t *testing.T) {
	f := newActiveCheckUpdateFixture(t, true, interceptor.Funcs{})
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.CheckType = "slurmJob"
	})
	f.reconcile(t)
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	require.Equal(t, f.key.Name+"-initial-run", jobs[0].Name)

	check := f.check(t)
	check.Status.SlurmJobsStatus.LastTransitionTime = metav1.Now()
	require.NoError(t, f.client.Status().Update(f.ctx, check))
	require.NoError(t, f.client.Delete(f.ctx, &jobs[0]))

	f.reconcile(t)
	require.Empty(t, f.jobs(t))
}

func TestActiveCheckUpdateStrategy_InitialJobFailureRetriesFreshInitialRun(t *testing.T) {
	failJobCreation := true
	f := newActiveCheckUpdateFixture(t, true, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*batchv1.Job); ok && failJobCreation {
				return errors.New("interrupt initial job creation")
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	_, err := f.r.Reconcile(f.ctx, ctrl.Request{NamespacedName: f.key})
	require.ErrorContains(t, err, "interrupt initial job creation")
	require.Empty(t, f.check(t).Status.JobSpecHash)

	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
	})
	failJobCreation = false
	f.restart()
	f.reconcile(t)
	f.reconcile(t)
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	assert.Equal(t, f.key.Name+"-initial-run", jobs[0].Name)
	assert.Equal(t, "sansible:v2", jobs[0].Spec.Template.Spec.Containers[0].Image)
}

func TestActiveCheckUpdateStrategy_InitialStatusFailureDoesNotBecomeUpdateRun(t *testing.T) {
	failRevisionWrite := true
	f := newActiveCheckUpdateFixture(t, true, interceptor.Funcs{
		SubResourcePatch: func(
			ctx context.Context, c client.Client, subresource string, obj client.Object,
			patch client.Patch, opts ...client.SubResourcePatchOption,
		) error {
			if _, ok := obj.(*slurmv1alpha1.ActiveCheck); ok && subresource == "status" && failRevisionWrite {
				failRevisionWrite = false
				return errors.New("interrupt initial revision write")
			}
			return c.SubResource(subresource).Patch(ctx, obj, patch, opts...)
		},
	})
	_, err := f.r.Reconcile(f.ctx, ctrl.Request{NamespacedName: f.key})
	require.ErrorContains(t, err, "interrupt initial revision write")
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	require.Empty(t, f.check(t).Status.JobSpecHash)
	f.finishJobs(t, batchv1.JobComplete)
	check := f.check(t)
	check.Status.K8sJobsStatus = slurmv1alpha1.ActiveCheckK8sJobsStatus{
		LastTransitionTime: metav1.Now(),
		LastJobName:        jobs[0].Name,
		LastJobStatus:      consts.ActiveCheckK8sJobStatusComplete,
	}
	require.NoError(t, f.client.Status().Update(f.ctx, check))

	f.restart()
	f.reconcile(t)
	assert.Len(t, f.jobs(t), 1)
	assert.NotEmpty(t, f.check(t).Status.JobSpecHash)
}

func TestActiveCheckUpdateStrategy_InitialCronJobFailureDoesNotBecomeUpdateRun(t *testing.T) {
	failCronJobCreation := true
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*batchv1.CronJob); ok && failCronJobCreation {
				return errors.New("interrupt initial cronjob creation")
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	_, err := f.r.Reconcile(f.ctx, ctrl.Request{NamespacedName: f.key})
	require.ErrorContains(t, err, "interrupt initial cronjob creation")
	require.Empty(t, f.check(t).Status.JobSpecHash)

	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
	})
	failCronJobCreation = false
	f.restart()
	f.reconcile(t)
	assert.Empty(t, f.jobs(t))
	var cronJob batchv1.CronJob
	require.NoError(t, f.client.Get(f.ctx, f.key, &cronJob))
	assert.Equal(t, "sansible:v2", cronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image)
}

func TestActiveCheckUpdateStrategy_UsesFreshTemplateWhenCronJobReadIsStale(t *testing.T) {
	serveStaleTemplate := false
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{
		Get: func(
			ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
		) error {
			if err := c.Get(ctx, key, obj, opts...); err != nil {
				return err
			}
			if cronJob, ok := obj.(*batchv1.CronJob); ok && serveStaleTemplate {
				cronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image = "sansible:v1"
			}
			return nil
		},
	})
	f.reconcile(t)
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
	})
	serveStaleTemplate = true
	f.reconcile(t)
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	assert.Equal(t, "sansible:v2", jobs[0].Spec.Template.Spec.Containers[0].Image)
}

func TestActiveCheckUpdateStrategy_EnrollsPreviouslyRunLegacyCheck(t *testing.T) {
	f := newActiveCheckUpdateFixture(t, true, interceptor.Funcs{})
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.UpdateStrategy = slurmv1alpha1.ActiveCheckUpdateStrategyRunOnJobSpecChange
	})
	check := f.check(t)
	check.Status.K8sJobsStatus = slurmv1alpha1.ActiveCheckK8sJobsStatus{
		LastTransitionTime: metav1.Now(),
		LastJobName:        "legacy-initial-run",
		LastJobStatus:      consts.ActiveCheckK8sJobStatusComplete,
	}
	require.NoError(t, f.client.Status().Update(f.ctx, check))
	check.Spec.SetDefaults()
	cronJob, err := render.RenderK8sCronJob(check, nil)
	require.NoError(t, err)
	cronJob.UID = "cronjob-uid"
	require.NoError(t, f.client.Create(f.ctx, &cronJob))

	f.reconcile(t)
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	assert.NotEqual(t, f.key.Name+"-initial-run", jobs[0].Name)
	assert.Equal(t, types.UID("cronjob-uid"), jobs[0].OwnerReferences[0].UID)
	f.reconcile(t)
	assert.Len(t, f.jobs(t), 1)
}

func TestActiveCheckUpdateStrategy_AppliesReferencedPodTemplateMetadata(t *testing.T) {
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{})
	f.reconcile(t)
	podTemplate := &corev1.PodTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "custom-jail-pod", Namespace: f.key.Namespace},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{"jail.example.com/revision": "v2"},
				Labels:      map[string]string{"jail.example.com/custom": "true"},
			},
		},
	}
	require.NoError(t, f.client.Create(f.ctx, podTemplate))
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.PodTemplateNameRef = ptr.To(podTemplate.Name)
	})
	f.reconcile(t)
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	assert.Equal(t, "v2", jobs[0].Spec.Template.Annotations["jail.example.com/revision"])
	assert.Equal(t, "true", jobs[0].Spec.Template.Labels["jail.example.com/custom"])
	var cronJob batchv1.CronJob
	require.NoError(t, f.client.Get(f.ctx, f.key, &cronJob))
	assert.Equal(t, jobs[0].Spec.Template, cronJob.Spec.JobTemplate.Spec.Template)
}

func TestActiveCheckUpdateStrategy_RollbackCreatesNewRun(t *testing.T) {
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{})
	f.reconcile(t)
	var names []string
	for _, image := range []string{"sansible:v2", "sansible:v1", "sansible:v2"} {
		f.finishJobs(t, batchv1.JobComplete)
		f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
			check.Spec.K8sJobSpec.JobContainer.Image = image
		})
		f.reconcile(t)
		jobs := f.jobs(t)
		require.Len(t, jobs, len(names)+1)
		for _, job := range jobs {
			if job.Status.Conditions == nil {
				assert.NotContains(t, names, job.Name)
				names = append(names, job.Name)
				assert.Equal(t, image, job.Spec.Template.Spec.Containers[0].Image)
			}
		}
	}
	require.Len(t, names, 3)
}

func TestActiveCheckUpdateStrategy_WaitsForPendingJobWithoutComponentLabel(t *testing.T) {
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{})
	f.reconcile(t)
	manualJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "manual-job", Namespace: f.key.Namespace},
		Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{consts.AnnotationActiveCheckName: f.key.Name}},
		}},
	}
	require.NoError(t, f.client.Create(f.ctx, manualJob))
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
	})
	result := f.reconcile(t)
	assert.Positive(t, result.RequeueAfter)
	require.Len(t, f.jobs(t), 1)

	f.finishJobs(t, batchv1.JobComplete)
	f.reconcile(t)
	assert.Len(t, f.jobs(t), 2)
}

func TestActiveCheckUpdateStrategy_RestartAfterSubmissionDoesNotDuplicate(t *testing.T) {
	failAcknowledgement := false
	hideSubmittedJob := false
	var baselineHash string
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{
		Get: func(
			ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
		) error {
			if _, ok := obj.(*batchv1.Job); ok && hideSubmittedJob {
				return apierrors.NewNotFound(batchv1.Resource("jobs"), key.Name)
			}
			return c.Get(ctx, key, obj, opts...)
		},
		SubResourcePatch: func(
			ctx context.Context, c client.Client, subresource string, obj client.Object,
			patch client.Patch, opts ...client.SubResourcePatchOption,
		) error {
			check, ok := obj.(*slurmv1alpha1.ActiveCheck)
			if subresource == "status" && ok && failAcknowledgement && check.Status.JobSpecHash != baselineHash {
				failAcknowledgement = false
				return errors.New("interrupt update acknowledgement")
			}
			return c.SubResource(subresource).Patch(ctx, obj, patch, opts...)
		},
	})
	f.reconcile(t)
	baselineHash = f.check(t).Status.JobSpecHash
	failAcknowledgement = true
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
	})
	_, err := f.r.Reconcile(f.ctx, ctrl.Request{NamespacedName: f.key})
	require.ErrorContains(t, err, "interrupt update acknowledgement")
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	assert.Equal(t, baselineHash, f.check(t).Status.JobSpecHash)

	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.Schedule = "*/5 * * * *"
	})
	hideSubmittedJob = true
	f.restart()
	f.reconcile(t)
	resumedJobs := f.jobs(t)
	require.Len(t, resumedJobs, 1)
	assert.Equal(t, jobs[0].Name, resumedJobs[0].Name)
	assert.NotEqual(t, baselineHash, f.check(t).Status.JobSpecHash)
}

func TestActiveCheckUpdateStrategy_CoalescesUnsubmittedUpdate(t *testing.T) {
	failSubmission := true
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*batchv1.Job); ok && failSubmission {
				return errors.New("interrupt job submission")
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	f.reconcile(t)
	baselineHash := f.check(t).Status.JobSpecHash
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
	})
	_, err := f.r.Reconcile(f.ctx, ctrl.Request{NamespacedName: f.key})
	require.ErrorContains(t, err, "interrupt job submission")
	require.Equal(t, baselineHash, f.check(t).Status.JobSpecHash)
	require.Empty(t, f.jobs(t))

	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v3"
	})
	failSubmission = false
	f.restart()
	f.reconcile(t)
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	assert.Equal(t, "sansible:v3", jobs[0].Spec.Template.Spec.Containers[0].Image)
	assert.NotEqual(t, baselineHash, f.check(t).Status.JobSpecHash)
}

func TestActiveCheckUpdateStrategy_DisablingSkipsUnsubmittedRun(t *testing.T) {
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*batchv1.Job); ok {
				return errors.New("interrupt job submission")
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	f.reconcile(t)
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
	})
	_, err := f.r.Reconcile(f.ctx, ctrl.Request{NamespacedName: f.key})
	require.Error(t, err)

	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.UpdateStrategy = slurmv1alpha1.ActiveCheckUpdateStrategyNone
	})
	f.reconcile(t)
	assert.Empty(t, f.jobs(t))

	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.UpdateStrategy = slurmv1alpha1.ActiveCheckUpdateStrategyRunOnJobSpecChange
	})
	f.reconcile(t)
	assert.Empty(t, f.jobs(t))
}

func TestActiveCheckUpdateStrategy_DoesNotRetryFailedRun(t *testing.T) {
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{})
	f.reconcile(t)
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
	})
	f.reconcile(t)
	f.finishJobs(t, batchv1.JobFailed)
	f.restart()
	f.reconcile(t)
	assert.Len(t, f.jobs(t), 1)
}

func TestActiveCheckUpdateStrategy_JobCleanupDoesNotRepeatRun(t *testing.T) {
	f := newActiveCheckUpdateFixture(t, false, interceptor.Funcs{})
	f.reconcile(t)
	f.update(t, func(check *slurmv1alpha1.ActiveCheck) {
		check.Spec.K8sJobSpec.JobContainer.Image = "sansible:v2"
	})
	f.reconcile(t)
	jobs := f.jobs(t)
	require.Len(t, jobs, 1)
	require.NoError(t, f.client.Delete(f.ctx, &jobs[0]))
	f.restart()
	f.reconcile(t)
	assert.Empty(t, f.jobs(t))
}
