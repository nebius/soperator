/*
Copyright 2025 Nebius B.V.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package sconfigcontroller

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/controller/sconfigcontroller/deferral"
	"nebius.ai/slurm-operator/internal/controllerconfig"
	"nebius.ai/slurm-operator/internal/logfield"
	"nebius.ai/slurm-operator/internal/slurmapi"
	"nebius.ai/slurm-operator/internal/utils/jailedpayload"
)

// ControllerName is the controller-runtime name of the JailedConfig reconciler.
const ControllerName = "jailedconfig"

const (
	configMapField = ".spec.configMap.name"

	defaultReconfigureWaitTimeout  = 5 * time.Minute
	defaultReconfigurePollInterval = 20 * time.Second
)

// Event reasons emitted against the JailedConfigs a reconfigure covers.
const (
	reasonReconfigured        = "Reconfigured"
	reasonReconfigureFailed   = "ReconfigureFailed"
	reasonReconfigureDeferred = "ReconfigureDeferred"
	reasonSlurmdNotRestarted  = "SlurmdNotRestarted"

	// actionReconfigure names what the controller did, as the events API asks for.
	actionReconfigure = "Reconfigure"
)

// obsoleteConditions were reported before reconfigure keys replaced update actions. They are dropped
// from the status, since nothing updates them anymore.
var obsoleteConditions = []string{"UpdateActionsCompleted", "ReconfigurePerformed"}

// JailedConfigReconciler reconciles a JailedConfig object
type JailedConfigReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// reader reads JailedConfigs past the informer cache. Whether a reconfigure is owed is decided
	// from the status the previous pass wrote, and a pass often starts right after one: read from
	// the cache, that status may not have arrived yet and the reconfigure would run twice.
	reader client.Reader

	clusterName             string
	recorder                events.EventRecorder
	slurmAPIClient          slurmapi.Client
	clock                   Clock
	fs                      Fs
	reconfigurePollInterval time.Duration
	reconfigureWaitTimeout  time.Duration
	quietWindow             deferral.Policy

	// groupLock keeps passes from overlapping: every pass writes into the same jail and a
	// reconfigure is cluster-wide, whichever JailedConfig triggered it.
	groupLock sync.Mutex
}

// +kubebuilder:rbac:groups=slurm.nebius.ai,resources=jailedconfigs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=slurm.nebius.ai,resources=jailedconfigs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=slurm.nebius.ai,resources=jailedconfigs/finalizers,verbs=update
// +kubebuilder:rbac:groups="core",resources=configmaps,verbs=get;list;watch
// +kubebuilder:rbac:groups="events.k8s.io",resources=events,verbs=create;patch

// Clock is used to fake timing for testing
type Clock interface {
	Now() time.Time
	After(duration time.Duration) <-chan time.Time
}

type realClock struct{}

var _ Clock = realClock{}

func (_ realClock) Now() time.Time { return time.Now() }

func (_ realClock) After(duration time.Duration) <-chan time.Time { return time.After(duration) }

func NewJailedConfigReconciler(
	client client.Client,
	reader client.Reader,
	scheme *runtime.Scheme,
	clusterName string,
	recorder events.EventRecorder,
	slurmAPIClient slurmapi.Client,
	fs Fs,
	reconfigurePollInterval time.Duration,
	reconfigureWaitTimeout time.Duration,
	quietWindow deferral.Policy,
) *JailedConfigReconciler {
	if reconfigurePollInterval == 0 {
		reconfigurePollInterval = defaultReconfigurePollInterval
	}
	if reconfigureWaitTimeout == 0 {
		reconfigureWaitTimeout = defaultReconfigureWaitTimeout
	}
	return &JailedConfigReconciler{
		Client:                  client,
		Scheme:                  scheme,
		reader:                  reader,
		clusterName:             clusterName,
		recorder:                recorder,
		slurmAPIClient:          slurmAPIClient,
		clock:                   realClock{},
		fs:                      fs,
		reconfigurePollInterval: reconfigurePollInterval,
		reconfigureWaitTimeout:  reconfigureWaitTimeout,
		quietWindow:             quietWindow,
	}
}

// Reconcile writes the files of a JailedConfig, together with the rest of its aggregation group,
// into the jail and reconfigures Slurm when the reconfigure keys of their ConfigMaps ask for it.
func (r *JailedConfigReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := logf.FromContext(ctx).WithValues(
		logfield.JailedConfigNamespace, req.Namespace,
		logfield.JailedConfigName, req.Name,
	)
	ctx = logf.IntoContext(ctx, logger)

	logger.V(1).Info("Reconciling JailedConfig")

	r.groupLock.Lock()
	defer r.groupLock.Unlock()

	jailedConfig := &slurmv1alpha1.JailedConfig{}
	if err := r.reader.Get(ctx, req.NamespacedName, jailedConfig); err != nil {
		if apierrors.IsNotFound(err) {
			// The files of a deleted JailedConfig stay in the jail: removing or truncating them could
			// break whatever still reads them, and a tombstone cannot fit an arbitrary file format.
			logger.V(1).Info("JailedConfig not found, it must have been deleted")
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get JailedConfig: %w", err)
	}

	members, lastRun, err := r.loadGroup(ctx, jailedConfig)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(members) == 0 {
		return ctrl.Result{}, nil
	}
	return r.reconcileGroup(ctx, members, lastRun)
}

// loadGroup returns the JailedConfigs reconciled together with the given one: its aggregation group,
// or the config alone when it has no aggregation key. Configs of other clusters are left out.
//
// It also returns when the cluster was last reconfigured, from every JailedConfig of the cluster:
// a reconfigure is cluster-wide, whichever config caused it, and the quiet window counts from it.
func (r *JailedConfigReconciler) loadGroup(ctx context.Context, jailedConfig *slurmv1alpha1.JailedConfig) ([]*member, time.Time, error) {
	if jailedConfig.Labels[consts.LabelInstanceKey] != r.clusterName {
		return nil, time.Time{}, nil
	}
	aggregationKey, aggregated := jailedConfig.Labels[consts.LabelJailedAggregationKey]

	jailedConfigs := &slurmv1alpha1.JailedConfigList{}
	err := r.reader.List(ctx, jailedConfigs,
		client.InNamespace(jailedConfig.Namespace),
		client.MatchingLabels{consts.LabelInstanceKey: r.clusterName},
	)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("list JailedConfigs of cluster %q: %w", r.clusterName, err)
	}

	var members []*member
	var lastRun time.Time
	for i := range jailedConfigs.Items {
		candidate := &jailedConfigs.Items[i]
		if at := reconfiguredAt(candidate.Status); at.After(lastRun) {
			lastRun = at
		}
		candidateKey, candidateAggregated := candidate.Labels[consts.LabelJailedAggregationKey]
		inGroup := candidate.Name == jailedConfig.Name
		if aggregated {
			inGroup = candidateAggregated && candidateKey == aggregationKey
		}
		if inGroup {
			members = append(members, newMember(candidate))
		}
	}
	slices.SortFunc(members, func(a, b *member) int {
		return strings.Compare(a.jailedConfig.Name, b.jailedConfig.Name)
	})
	return members, lastRun, nil
}

func (r *JailedConfigReconciler) reconcileGroup(ctx context.Context, members []*member, lastRun time.Time) (ctrl.Result, error) {
	logger := logf.FromContext(ctx)

	if err := r.renderPayloads(ctx, members); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.writeFiles(ctx, members); err != nil {
		return ctrl.Result{}, err
	}

	now := metav1.NewTime(r.clock.Now()).Rfc3339Copy()
	plan := planReconfigure(members, r.quietWindow, now, lastRun)

	if plan.now {
		if err := r.reconfigure(ctx, members, now); err != nil {
			return ctrl.Result{}, err
		}
	} else {
		r.reportReconfigureState(members, plan)
	}

	if err := r.patchStatuses(ctx, members); err != nil {
		return ctrl.Result{}, err
	}
	if !plan.fireAt.IsZero() {
		logger.V(1).Info("Deferring the Slurm reconfigure", "fireAt", plan.fireAt)
		return ctrl.Result{RequeueAfter: plan.fireAt.Sub(now.Time)}, nil
	}
	return ctrl.Result{}, nil
}

// renderPayloads reads the ConfigMap of every member and renders its files. The reconfigure keys
// come from the same ConfigMap version as the files, so a key is never taken for content it was not
// written with.
func (r *JailedConfigReconciler) renderPayloads(ctx context.Context, members []*member) error {
	logger := logf.FromContext(ctx)

	for _, m := range members {
		for _, obsolete := range obsoleteConditions {
			meta.RemoveStatusCondition(&m.status.Conditions, obsolete)
		}

		configMap := &corev1.ConfigMap{}
		err := r.Get(ctx, types.NamespacedName{
			Name:      m.jailedConfig.Spec.ConfigMap.Name,
			Namespace: m.jailedConfig.Namespace,
		}, configMap)
		if apierrors.IsNotFound(err) {
			// Creating the ConfigMap triggers another pass.
			logger.Info("ConfigMap not found, skipping the JailedConfig",
				"configMap", m.jailedConfig.Spec.ConfigMap.Name, "jailedConfig", m.jailedConfig.Name)
			m.setCondition(slurmv1alpha1.FilesWritten, metav1.ConditionFalse, slurmv1alpha1.ReasonNotFound,
				"ConfigMap not found, files were not written")
			continue
		}
		if err != nil {
			return fmt.Errorf("get ConfigMap %s for %s/%s: %w",
				m.jailedConfig.Spec.ConfigMap.Name, m.jailedConfig.Namespace, m.jailedConfig.Name, err)
		}

		payload, err := jailedpayload.Make(&m.jailedConfig.Spec, configMap)
		if err != nil {
			return reconcile.TerminalError(fmt.Errorf("make payload of JailedConfig %s/%s: %w",
				m.jailedConfig.Namespace, m.jailedConfig.Name, err))
		}
		m.payload = payload
		m.keys = jailedpayload.ReconfigureKeysOf(configMap)
	}
	return nil
}

// writeFiles replaces the files of every rendered member in one batch, so readers never see a group
// that is half old and half new.
func (r *JailedConfigReconciler) writeFiles(ctx context.Context, members []*member) (err error) {
	logger := logf.FromContext(ctx)

	filesBatch := NewReplacedFilesBatch(r.fs)
	defer func() {
		err = errors.Join(err, filesBatch.Cleanup())
	}()

	var filesCount int
	for _, m := range members {
		for path, file := range m.payload {
			if err := filesBatch.Replace(path, file.Data, os.FileMode(file.Mode)); err != nil {
				return fmt.Errorf("replace file %q of JailedConfig %s/%s: %w",
					path, m.jailedConfig.Namespace, m.jailedConfig.Name, err)
			}
		}
		filesCount += len(m.payload)
	}
	if err := filesBatch.Finish(); err != nil {
		return fmt.Errorf("finish replacing files in FS: %w", err)
	}
	logger.V(1).Info("Wrote files", logfield.JailedConfigFilesCount, filesCount)

	for _, m := range members {
		if m.payload == nil {
			continue
		}
		m.written = true
		m.status.AppliedHash = jailedpayload.Hash(m.payload)
		m.setCondition(slurmv1alpha1.FilesWritten, metav1.ConditionTrue, slurmv1alpha1.ReasonSuccess,
			"Files were written to jail FS")
	}
	return nil
}

// reconfigure runs a Slurm reconfigure over the files the members just wrote.
//
// The members' status is marked first, in a patch of its own: once the request is sent, slurmctld
// may re-read the new files at any moment, so the keys of the previous reconfigure must stop
// standing for what Slurm has loaded. An attempt cut short by a failure or a controller restart
// then still owes a reconfigure, even when the content returns to the previous version.
//
// Once slurmctld has accepted the request, the keys the files were written with are recorded,
// whether or not every slurmd restarts in time: running the reconfigure again would not help a
// slurmd that does not restart, and on a large cluster it would restart them all again.
func (r *JailedConfigReconciler) reconfigure(ctx context.Context, members []*member, startedAt metav1.Time) error {
	logger := logf.FromContext(ctx)

	for _, m := range members {
		if !m.written {
			continue
		}
		m.status.Reconfigured = &slurmv1alpha1.ReconfiguredState{Time: &startedAt}
		m.setCondition(slurmv1alpha1.Reconfigured, metav1.ConditionFalse, slurmv1alpha1.ReasonInProgress,
			"Slurm is being reconfigured")
	}
	if err := r.patchStatuses(ctx, members); err != nil {
		return fmt.Errorf("mark the reconfigure as started: %w", err)
	}

	logger.Info("Reconfiguring Slurm")
	startTimes, err := r.requestReconfigure(ctx)
	if err != nil {
		r.reportReconfigureFailed(members, err)
		return errors.Join(fmt.Errorf("reconfigure Slurm cluster: %w", err), r.patchStatuses(ctx, members))
	}
	r.recordReconfigured(members)

	if err := r.waitForSlurmdRestart(ctx, startTimes); err != nil {
		logger.Error(err, "Slurm was reconfigured, but slurmd did not restart on every node")
		r.reportSlurmdNotRestarted(members, err)
	}
	return nil
}

// recordReconfigured records the reconfigure on every member whose files Slurm re-read, whichever
// member asked for it: the reconfigure covered them all, so a member whose deferred reconfigure was
// waiting is settled too.
func (r *JailedConfigReconciler) recordReconfigured(members []*member) {
	finishedAt := metav1.NewTime(r.clock.Now()).Rfc3339Copy()
	for _, m := range members {
		if !m.written {
			continue
		}
		m.status.Reconfigured = &slurmv1alpha1.ReconfiguredState{
			ImmediateKey: m.keys.Immediate,
			DeferredKey:  m.keys.Deferred,
			Time:         &finishedAt,
		}
		m.status.PendingReconfigure = nil
		m.setCondition(slurmv1alpha1.Reconfigured, metav1.ConditionTrue, slurmv1alpha1.ReasonSuccess,
			"Slurm re-read the files of this config")
		r.event(m, corev1.EventTypeNormal, reasonReconfigured, "slurmctld re-read the configs written for this JailedConfig")
	}
}

func (r *JailedConfigReconciler) reportReconfigureFailed(members []*member, reconfigureErr error) {
	message := fmt.Sprintf("Slurm reconfigure failed: %v", reconfigureErr)
	for _, m := range members {
		if !m.written {
			continue
		}
		m.setCondition(slurmv1alpha1.Reconfigured, metav1.ConditionFalse, slurmv1alpha1.ReasonFailed, message)
		r.event(m, corev1.EventTypeWarning, reasonReconfigureFailed, message)
	}
}

func (r *JailedConfigReconciler) reportSlurmdNotRestarted(members []*member, waitErr error) {
	message := fmt.Sprintf("slurmctld re-read the files, but slurmd did not restart on every node: %v", waitErr)
	for _, m := range members {
		if !m.written {
			continue
		}
		m.setCondition(slurmv1alpha1.Reconfigured, metav1.ConditionTrue, slurmv1alpha1.ReasonNodesNotRestarted, message)
		r.event(m, corev1.EventTypeWarning, reasonSlurmdNotRestarted, message)
	}
}

// reportReconfigureState sets the Reconfigured condition of every written member on a pass that
// does not reconfigure. A condition that already says no reconfigure is owed is kept, so that it
// still tells how the last reconfigure went.
func (r *JailedConfigReconciler) reportReconfigureState(members []*member, plan reconfigurePlan) {
	for _, m := range members {
		if !m.written {
			continue
		}
		if m.status.PendingReconfigure != nil {
			message := fmt.Sprintf("Slurm reconfigure waits for the quiet window until %s", plan.fireAt.UTC().Format(time.RFC3339))
			m.setCondition(slurmv1alpha1.Reconfigured, metav1.ConditionFalse, slurmv1alpha1.ReasonDeferred, message)
			if m.jailedConfig.Status.PendingReconfigure == nil {
				r.event(m, corev1.EventTypeNormal, reasonReconfigureDeferred, message)
			}
			continue
		}
		if meta.IsStatusConditionTrue(m.status.Conditions, string(slurmv1alpha1.Reconfigured)) {
			continue
		}
		if m.keys == (jailedpayload.ReconfigureKeys{}) {
			m.setCondition(slurmv1alpha1.Reconfigured, metav1.ConditionTrue, slurmv1alpha1.ReasonNotRequested,
				"ConfigMap carries no reconfigure keys")
		} else {
			m.setCondition(slurmv1alpha1.Reconfigured, metav1.ConditionTrue, slurmv1alpha1.ReasonSuccess,
				"Slurm re-read the files of this config")
		}
	}
}

func (m *member) setCondition(conditionType slurmv1alpha1.JailedConfigConditionType, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&m.status.Conditions, metav1.Condition{
		Type:               string(conditionType),
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: m.jailedConfig.Generation,
	})
}

// patchStatuses writes the status each member arrived at, skipping the members it did not change.
// A patched member keeps the written object as the base of a later patch in the same pass.
func (r *JailedConfigReconciler) patchStatuses(ctx context.Context, members []*member) error {
	var errs []error
	for _, m := range members {
		if equality.Semantic.DeepEqual(m.jailedConfig.Status, m.status) {
			continue
		}
		patched := m.jailedConfig.DeepCopy()
		patched.Status = *m.status.DeepCopy()
		if err := r.Status().Patch(ctx, patched, client.MergeFrom(m.jailedConfig)); err != nil {
			errs = append(errs, fmt.Errorf("patch status of JailedConfig %s/%s: %w",
				m.jailedConfig.Namespace, m.jailedConfig.Name, err))
			continue
		}
		m.jailedConfig = patched
	}
	return errors.Join(errs...)
}

// event records an event on the member's JailedConfig, which makes reconfigures visible in
// `kubectl describe jailedconfig` without reading the controller logs.
func (r *JailedConfigReconciler) event(m *member, eventType, reason, note string) {
	if r.recorder == nil {
		return
	}
	r.recorder.Eventf(m.jailedConfig, nil, eventType, reason, actionReconfigure, "%s", note)
}

// SetupWithManager sets up the controller with the Manager.
func (r *JailedConfigReconciler) SetupWithManager(mgr ctrl.Manager, maxConcurrency int, cacheSyncTimeout time.Duration) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &slurmv1alpha1.JailedConfig{}, configMapField, func(rawObj client.Object) []string {
		jailedConfig := rawObj.(*slurmv1alpha1.JailedConfig)
		if jailedConfig.Spec.ConfigMap.Name == "" {
			return nil
		}
		return []string{jailedConfig.Spec.ConfigMap.Name}
	}); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&slurmv1alpha1.JailedConfig{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(
			&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.findObjectsForConfigMap),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}),
		).
		Named(ControllerName).
		WithOptions(controllerconfig.ControllerOptionsWithRateLimit(maxConcurrency, cacheSyncTimeout, 15*time.Second, 1*time.Minute)).
		Complete(controllerconfig.NamedReconciler(ControllerName, r))
}

func (r *JailedConfigReconciler) findObjectsForConfigMap(ctx context.Context, configMapObject client.Object) []reconcile.Request {
	jailedConfigs := &slurmv1alpha1.JailedConfigList{}
	listOps := &client.ListOptions{
		FieldSelector: fields.OneTermEqualSelector(configMapField, configMapObject.GetName()),
		Namespace:     configMapObject.GetNamespace(),
	}
	err := r.List(ctx, jailedConfigs, listOps)
	if err != nil {
		return []reconcile.Request{}
	}

	requests := make([]reconcile.Request, len(jailedConfigs.Items))
	for i, item := range jailedConfigs.Items {
		requests[i] = reconcile.Request{
			NamespacedName: types.NamespacedName{
				Name:      item.GetName(),
				Namespace: item.GetNamespace(),
			},
		}
	}
	return requests
}
