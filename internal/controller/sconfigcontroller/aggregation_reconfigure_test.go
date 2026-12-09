package sconfigcontroller

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v0044 "github.com/SlinkyProject/slurm-client/api/v0044"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	fakes "nebius.ai/slurm-operator/internal/controller/sconfigcontroller/fake"
	slurmapifake "nebius.ai/slurm-operator/internal/slurmapi/fake"
	"nebius.ai/slurm-operator/internal/utils/jailedpayload"
)

const (
	slurmConfigsName = "slurm-configs"
	topologyName     = "topology-config"
	slurmConfPath    = "/etc/slurm/slurm.conf"
	topologyPath     = "/etc/slurm/topology.yaml"
)

// testGroup is the real pairing: a Slurm configs JailedConfig and a topology one in the same
// aggregation group, each with its ConfigMap. Every pass gets fresh mocks, so a pass that is not
// expected to reconfigure fails on any Slurm API call.
type testGroup struct {
	sctrl    *JailedConfigReconciler
	slurmapi *slurmapifake.MockClient
	fs       *fakes.MockFs
	clock    *fakes.MockClock
	client   client.Client
	recorder *events.FakeRecorder

	now time.Time
	// trigger is the JailedConfig whose reconcile request starts a pass; any member covers the group.
	trigger string
	// statusPatches counts the JailedConfig status patches by JailedConfig name.
	statusPatches map[string]int
}

func newTestGroup(t *testing.T) *testGroup {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, slurmv1alpha1.AddToScheme(scheme))

	configMap := func(name string, keys jailedpayload.ReconfigureKeys) *corev1.ConfigMap {
		cm := &corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{Kind: "ConfigMap", APIVersion: "v1"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Data:       map[string]string{"k": name + " v1"},
		}
		keys.ApplyTo(cm)
		return cm
	}
	jailedConfig := func(name, path string) *slurmv1alpha1.JailedConfig {
		return &slurmv1alpha1.JailedConfig{
			TypeMeta: metav1.TypeMeta{Kind: "JailedConfig", APIVersion: "slurm.nebius.ai/v1alpha1"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, Labels: map[string]string{
				consts.LabelJailedAggregationKey: consts.LabelJailedAggregationCommonValue,
				consts.LabelInstanceKey:          "test-cluster",
			}},
			Spec: slurmv1alpha1.JailedConfigSpec{
				ConfigMap: slurmv1alpha1.ConfigMapReference{Name: name},
				Items:     []corev1.KeyToPath{{Key: "k", Path: path}},
			},
		}
	}
	slurmJC := jailedConfig(slurmConfigsName, slurmConfPath)
	topologyJC := jailedConfig(topologyName, topologyPath)

	g := &testGroup{
		recorder:      events.NewFakeRecorder(100),
		now:           testStart,
		trigger:       topologyName,
		statusPatches: map[string]int{},
	}
	g.client = fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(slurmJC, topologyJC).
		WithRuntimeObjects(
			configMap(slurmConfigsName, jailedpayload.ReconfigureKeys{Immediate: "slurm-1"}), slurmJC,
			configMap(topologyName, jailedpayload.ReconfigureKeys{Immediate: "structure-1", Deferred: "order-1"}), topologyJC,
		).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(
				ctx context.Context, c client.Client, subResourceName string,
				obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption,
			) error {
				if _, ok := obj.(*slurmv1alpha1.JailedConfig); ok && subResourceName == "status" {
					g.statusPatches[obj.GetName()]++
				}
				return c.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()
	g.restart(t)
	return g
}

// restart replaces the reconciler with a new one over the same API objects, as a restarted
// sconfigcontroller pod would start.
func (g *testGroup) restart(t *testing.T) {
	t.Helper()
	g.sctrl = NewJailedConfigReconciler(g.client, g.client, g.client.Scheme(), "test-cluster",
		g.recorder, nil, nil, time.Second, time.Minute, testQuietWindow)
}

func (g *testGroup) getConfigMap(t *testing.T, name string) *corev1.ConfigMap {
	t.Helper()
	configMap := &corev1.ConfigMap{}
	require.NoError(t, g.client.Get(context.Background(),
		types.NamespacedName{Name: name, Namespace: testNamespace}, configMap))
	return configMap
}

// publish stands in for the owner of a ConfigMap writing content and reconfigure keys in one
// update. Empty arguments keep what is there.
func (g *testGroup) publish(t *testing.T, name, content string, keys jailedpayload.ReconfigureKeys) {
	t.Helper()
	configMap := g.getConfigMap(t, name)
	if content != "" {
		configMap.Data = map[string]string{"k": content}
	}
	keys.ApplyTo(configMap)
	require.NoError(t, g.client.Update(context.Background(), configMap))
}

func (g *testGroup) get(t *testing.T, name string) *slurmv1alpha1.JailedConfig {
	t.Helper()
	jailedConfig := &slurmv1alpha1.JailedConfig{}
	require.NoError(t, g.client.Get(context.Background(),
		types.NamespacedName{Name: name, Namespace: testNamespace}, jailedConfig))
	return jailedConfig
}

// prepare gives the next pass fresh mocks that expect every existing ConfigMap to be written.
func (g *testGroup) prepare(t *testing.T) {
	t.Helper()
	g.slurmapi = slurmapifake.NewMockClient(t)
	g.fs = fakes.NewMockFs(t)
	g.clock = newTestClock(t, func() time.Time { return g.now })
	g.sctrl.slurmAPIClient = g.slurmapi
	g.sctrl.fs = g.fs
	g.sctrl.clock = g.clock

	for name, path := range map[string]string{slurmConfigsName: slurmConfPath, topologyName: topologyPath} {
		configMap := &corev1.ConfigMap{}
		err := g.client.Get(context.Background(), types.NamespacedName{Name: name, Namespace: testNamespace}, configMap)
		if err != nil {
			require.NoError(t, client.IgnoreNotFound(err))
			continue
		}
		prepareFs(g.fs, "/etc/slurm", path, []byte(configMap.Data["k"]), os.FileMode(0o644))
	}
}

func (g *testGroup) reconcile() (ctrl.Result, error) {
	return g.sctrl.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: g.trigger, Namespace: testNamespace},
	})
}

// passWithoutReconfigure runs a pass that must not touch the Slurm API.
func (g *testGroup) passWithoutReconfigure(t *testing.T) ctrl.Result {
	t.Helper()
	g.prepare(t)
	result, err := g.reconcile()
	require.NoError(t, err)
	return result
}

// passWithReconfigure runs a pass that must reconfigure Slurm exactly once.
func (g *testGroup) passWithReconfigure(t *testing.T) {
	t.Helper()
	g.prepare(t)
	prepareSlurmApi(g.slurmapi, g.clock).Once()
	result, err := g.reconcile()
	require.NoError(t, err)
	require.Zero(t, result.RequeueAfter)
}

// settle runs the first pass, which reconfigures because nothing was ever reconfigured, and resets
// what the test observes.
func (g *testGroup) settle(t *testing.T) {
	t.Helper()
	g.passWithReconfigure(t)
	g.statusPatches = map[string]int{}
	g.drainEvents()
}

func (g *testGroup) drainEvents() []string {
	var recorded []string
	for len(g.recorder.Events) > 0 {
		recorded = append(recorded, <-g.recorder.Events)
	}
	return recorded
}

func (g *testGroup) advance(d time.Duration) { g.now = g.now.Add(d) }

func reconfiguredCondition(jailedConfig *slurmv1alpha1.JailedConfig) *metav1.Condition {
	return meta.FindStatusCondition(jailedConfig.Status.Conditions, string(slurmv1alpha1.Reconfigured))
}

func TestGroup_FirstPassReconfiguresOnceAndRecordsTheKeys(t *testing.T) {
	g := newTestGroup(t)

	g.passWithReconfigure(t)

	slurm := g.get(t, slurmConfigsName)
	require.NotNil(t, slurm.Status.Reconfigured)
	assert.Equal(t, "slurm-1", slurm.Status.Reconfigured.ImmediateKey)
	assert.Empty(t, slurm.Status.Reconfigured.DeferredKey)
	assert.Equal(t, payloadHash(slurmConfPath, "slurm-configs v1"), slurm.Status.AppliedHash)

	topology := g.get(t, topologyName)
	require.NotNil(t, topology.Status.Reconfigured)
	assert.Equal(t, "structure-1", topology.Status.Reconfigured.ImmediateKey)
	assert.Equal(t, "order-1", topology.Status.Reconfigured.DeferredKey)
	assert.True(t, topology.Status.Reconfigured.Time.Time.Equal(testStart))
	assert.Equal(t, metav1.ConditionTrue, reconfiguredCondition(topology).Status)

	assert.Equal(t, map[string]int{slurmConfigsName: 2, topologyName: 2}, g.statusPatches,
		"a pass that reconfigures patches each status twice: before the request and after it")

	recorded := g.drainEvents()
	require.Len(t, recorded, 2, "the reconfigure is recorded on every config it covered")
	for _, event := range recorded {
		assert.Contains(t, event, corev1.EventTypeNormal)
		assert.Contains(t, event, reasonReconfigured)
	}
}

func TestGroup_UnchangedPassDoesNothing(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)
	g.advance(time.Hour)

	result := g.passWithoutReconfigure(t)

	assert.Zero(t, result.RequeueAfter)
	assert.Empty(t, g.statusPatches, "a pass that changes nothing writes no status")
	assert.Empty(t, g.drainEvents())
}

func TestGroup_ImmediateKeyReconfiguresAtOnce(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)
	g.advance(time.Minute)

	g.publish(t, slurmConfigsName, "slurm-configs v2", jailedpayload.ReconfigureKeys{Immediate: "slurm-2"})
	g.trigger = slurmConfigsName
	g.passWithReconfigure(t)

	slurm := g.get(t, slurmConfigsName)
	assert.Equal(t, "slurm-2", slurm.Status.Reconfigured.ImmediateKey)
	assert.Equal(t, payloadHash(slurmConfPath, "slurm-configs v2"), slurm.Status.AppliedHash)
	assert.True(t, g.get(t, topologyName).Status.Reconfigured.Time.Time.Equal(g.now),
		"the reconfigure covered the whole group")

	g.passWithoutReconfigure(t)
}

// A pod moving to another node changes the topology file but none of its keys.
func TestGroup_ContentChangeWithoutKeyChangeOnlyWritesFiles(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)
	g.advance(time.Minute)

	g.publish(t, topologyName, "topology with a moved pod", jailedpayload.ReconfigureKeys{})
	result := g.passWithoutReconfigure(t)

	assert.Zero(t, result.RequeueAfter)
	topology := g.get(t, topologyName)
	assert.Equal(t, payloadHash(topologyPath, "topology with a moved pod"), topology.Status.AppliedHash)
	assert.Equal(t, metav1.ConditionTrue, reconfiguredCondition(topology).Status)
	assert.Equal(t, map[string]int{topologyName: 1}, g.statusPatches)
}

func TestGroup_DeferredKeyWaitsForTheQuietWindow(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)

	// 12:03, a reorder: the debounce would end at 12:04, the cooldown holds until 12:15.
	g.advance(3 * time.Minute)
	g.publish(t, topologyName, "topology reordered", jailedpayload.ReconfigureKeys{Deferred: "order-2"})
	result := g.passWithoutReconfigure(t)

	assert.Equal(t, 12*time.Minute, result.RequeueAfter)
	topology := g.get(t, topologyName)
	require.NotNil(t, topology.Status.PendingReconfigure)
	assert.Equal(t, "order-2", topology.Status.PendingReconfigure.DeferredKey)
	assert.Equal(t, "order-1", topology.Status.Reconfigured.DeferredKey)
	condition := reconfiguredCondition(topology)
	assert.Equal(t, metav1.ConditionFalse, condition.Status)
	assert.Equal(t, slurmv1alpha1.ReasonDeferred, condition.Reason)
	assert.Contains(t, condition.Message, "2026-12-03T12:15:00Z")
	recorded := g.drainEvents()
	require.Len(t, recorded, 1)
	assert.Contains(t, recorded[0], reasonReconfigureDeferred)

	// 12:10, another reorder joins the same wait.
	g.advance(7 * time.Minute)
	g.publish(t, topologyName, "topology reordered again", jailedpayload.ReconfigureKeys{Deferred: "order-3"})
	result = g.passWithoutReconfigure(t)

	assert.Equal(t, 5*time.Minute, result.RequeueAfter)
	pending := g.get(t, topologyName).Status.PendingReconfigure
	assert.True(t, pending.Since.Time.Equal(testStart.Add(3*time.Minute)), "the wait keeps its start")
	assert.True(t, pending.LastChange.Time.Equal(testStart.Add(10*time.Minute)))
	assert.Empty(t, g.drainEvents(), "the wait is announced once")

	// 12:12, a pod moves: the file changes, the keys and the wait do not.
	g.advance(2 * time.Minute)
	g.publish(t, topologyName, "topology reordered again, pod moved", jailedpayload.ReconfigureKeys{})
	result = g.passWithoutReconfigure(t)

	assert.Equal(t, 3*time.Minute, result.RequeueAfter)
	assert.Equal(t, "order-3", g.get(t, topologyName).Status.PendingReconfigure.DeferredKey)

	// 12:15, one reconfigure for both reorders.
	g.advance(3 * time.Minute)
	g.passWithReconfigure(t)

	topology = g.get(t, topologyName)
	assert.Nil(t, topology.Status.PendingReconfigure)
	assert.Equal(t, "order-3", topology.Status.Reconfigured.DeferredKey)
	assert.Equal(t, metav1.ConditionTrue, reconfiguredCondition(topology).Status)

	g.passWithoutReconfigure(t)
}

func TestGroup_DeferredWaitSurvivesARestart(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)
	g.advance(3 * time.Minute)
	g.publish(t, topologyName, "topology reordered", jailedpayload.ReconfigureKeys{Deferred: "order-2"})
	g.passWithoutReconfigure(t)

	g.restart(t)
	g.advance(5 * time.Minute)
	result := g.passWithoutReconfigure(t)
	assert.Equal(t, 7*time.Minute, result.RequeueAfter, "the restarted controller keeps waiting")

	g.restart(t)
	g.advance(7 * time.Minute)
	g.passWithReconfigure(t)
	assert.Equal(t, "order-2", g.get(t, topologyName).Status.Reconfigured.DeferredKey)
}

func TestGroup_ImmediateReconfigureSettlesAWaitingDeferredOne(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)
	g.advance(3 * time.Minute)
	g.publish(t, topologyName, "topology reordered", jailedpayload.ReconfigureKeys{Deferred: "order-2"})
	g.passWithoutReconfigure(t)

	g.advance(time.Minute)
	g.publish(t, slurmConfigsName, "slurm-configs v2", jailedpayload.ReconfigureKeys{Immediate: "slurm-2"})
	g.passWithReconfigure(t)

	topology := g.get(t, topologyName)
	assert.Nil(t, topology.Status.PendingReconfigure)
	assert.Equal(t, "order-2", topology.Status.Reconfigured.DeferredKey)

	g.advance(time.Hour)
	assert.Zero(t, g.passWithoutReconfigure(t).RequeueAfter)
}

// A reorder undone before the quiet window ends leaves Slurm with the order it has loaded.
func TestGroup_DeferredKeyReturningDropsTheWait(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)
	g.advance(3 * time.Minute)
	g.publish(t, topologyName, "topology reordered", jailedpayload.ReconfigureKeys{Deferred: "order-2"})
	g.passWithoutReconfigure(t)

	g.advance(time.Minute)
	g.publish(t, topologyName, "topology-config v1", jailedpayload.ReconfigureKeys{Deferred: "order-1"})
	result := g.passWithoutReconfigure(t)

	assert.Zero(t, result.RequeueAfter)
	topology := g.get(t, topologyName)
	assert.Nil(t, topology.Status.PendingReconfigure)
	assert.Equal(t, metav1.ConditionTrue, reconfiguredCondition(topology).Status)
}

func TestGroup_FailedReconfigureIsRetried(t *testing.T) {
	g := newTestGroup(t)

	g.prepare(t)
	prepareFailingSlurmApi(g.slurmapi)
	_, err := g.reconcile()
	require.ErrorContains(t, err, "slurmrestd is down")

	topology := g.get(t, topologyName)
	require.NotNil(t, topology.Status.Reconfigured)
	assert.Empty(t, topology.Status.Reconfigured.ImmediateKey, "a failed reconfigure is not recorded")
	assert.Empty(t, topology.Status.Reconfigured.DeferredKey)
	assert.True(t, topology.Status.Reconfigured.Time.Time.Equal(testStart), "the attempt counts for the cooldown")
	assert.Equal(t, payloadHash(topologyPath, "topology-config v1"), topology.Status.AppliedHash,
		"the files are in the jail whatever the reconfigure did")
	condition := reconfiguredCondition(topology)
	assert.Equal(t, metav1.ConditionFalse, condition.Status)
	assert.Equal(t, slurmv1alpha1.ReasonFailed, condition.Reason)
	recorded := g.drainEvents()
	require.Len(t, recorded, 2)
	for _, event := range recorded {
		assert.Contains(t, event, corev1.EventTypeWarning)
		assert.Contains(t, event, reasonReconfigureFailed)
	}

	g.passWithReconfigure(t)
	assert.Equal(t, "structure-1", g.get(t, topologyName).Status.Reconfigured.ImmediateKey)
	assert.Equal(t, metav1.ConditionTrue, reconfiguredCondition(g.get(t, topologyName)).Status)
}

// slurmctld may have re-read the new files before the attempt failed. Going back to the content
// of the last reconfigure must therefore still reconfigure.
func TestGroup_InterruptedReconfigureIsNotTakenForThePreviousOne(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)
	g.advance(time.Minute)

	g.publish(t, slurmConfigsName, "slurm-configs v2", jailedpayload.ReconfigureKeys{Immediate: "slurm-2"})
	g.prepare(t)
	prepareFailingSlurmApi(g.slurmapi)
	_, err := g.reconcile()
	require.ErrorContains(t, err, "slurmrestd is down")

	g.publish(t, slurmConfigsName, "slurm-configs v1", jailedpayload.ReconfigureKeys{Immediate: "slurm-1"})
	g.passWithReconfigure(t)
	assert.Equal(t, "slurm-1", g.get(t, slurmConfigsName).Status.Reconfigured.ImmediateKey)
}

// Once slurmctld accepted the reconfigure, a slurmd that does not restart is reported, not
// reconfigured for again.
func TestGroup_SlurmdNotRestartingStillRecordsTheReconfigure(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)
	g.advance(time.Minute)

	g.publish(t, slurmConfigsName, "slurm-configs v2", jailedpayload.ReconfigureKeys{Immediate: "slurm-2"})
	g.prepare(t)
	prepareSlurmApiWithoutRestart(g.slurmapi)
	result, err := g.reconcile()
	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)

	slurm := g.get(t, slurmConfigsName)
	assert.Equal(t, "slurm-2", slurm.Status.Reconfigured.ImmediateKey)
	condition := reconfiguredCondition(slurm)
	assert.Equal(t, metav1.ConditionTrue, condition.Status)
	assert.Equal(t, slurmv1alpha1.ReasonNodesNotRestarted, condition.Reason)
	var warnings int
	for _, event := range g.drainEvents() {
		if strings.Contains(event, reasonSlurmdNotRestarted) {
			assert.Contains(t, event, corev1.EventTypeWarning)
			warnings++
		}
	}
	assert.Equal(t, 2, warnings, "every config the reconfigure covered reports it")

	g.advance(time.Hour)
	g.passWithoutReconfigure(t)
	assert.Equal(t, slurmv1alpha1.ReasonNodesNotRestarted, reconfiguredCondition(g.get(t, slurmConfigsName)).Reason,
		"an idle pass keeps the report of the last reconfigure")

	// Going back to the previous content is a change Slurm has to re-read.
	g.publish(t, slurmConfigsName, "slurm-configs v1", jailedpayload.ReconfigureKeys{Immediate: "slurm-1"})
	g.passWithReconfigure(t)
	assert.Equal(t, "slurm-1", g.get(t, slurmConfigsName).Status.Reconfigured.ImmediateKey)
}

// A reconfigure caused by a config outside the group counts for the cooldown too.
func TestGroup_CooldownCountsReconfiguresOfOtherConfigs(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)

	g.advance(time.Hour)
	standalone := &slurmv1alpha1.JailedConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "standalone", Namespace: testNamespace, Labels: map[string]string{
			consts.LabelInstanceKey: "test-cluster",
		}},
		Spec: slurmv1alpha1.JailedConfigSpec{ConfigMap: slurmv1alpha1.ConfigMapReference{Name: "standalone"}},
	}
	require.NoError(t, g.client.Create(context.Background(), standalone))
	reconfiguredAt := metav1.NewTime(g.now.Add(-time.Minute))
	standalone.Status.Reconfigured = &slurmv1alpha1.ReconfiguredState{ImmediateKey: "standalone-1", Time: &reconfiguredAt}
	require.NoError(t, g.client.Status().Update(context.Background(), standalone))

	g.publish(t, topologyName, "topology reordered", jailedpayload.ReconfigureKeys{Deferred: "order-2"})
	result := g.passWithoutReconfigure(t)
	assert.Equal(t, 14*time.Minute, result.RequeueAfter)
}

// A key written while a reconfigure runs belongs to content Slurm has not read: the reconfigure
// records the keys its files were read with, so the newer key still owes one.
func TestGroup_KeyChangedDuringAReconfigureIsNotLost(t *testing.T) {
	g := newTestGroup(t)
	g.settle(t)
	g.advance(time.Minute)

	g.publish(t, topologyName, "topology with a new block", jailedpayload.ReconfigureKeys{Immediate: "structure-2"})
	g.prepare(t)
	prepareSlurmApi(g.slurmapi, g.clock).Once().Run(func(mock.Arguments) {
		g.publish(t, topologyName, "topology with two new blocks", jailedpayload.ReconfigureKeys{Immediate: "structure-3"})
	})
	_, err := g.reconcile()
	require.NoError(t, err)

	topology := g.get(t, topologyName)
	assert.Equal(t, "structure-2", topology.Status.Reconfigured.ImmediateKey)
	assert.Equal(t, payloadHash(topologyPath, "topology with a new block"), topology.Status.AppliedHash)

	g.passWithReconfigure(t)
	topology = g.get(t, topologyName)
	assert.Equal(t, "structure-3", topology.Status.Reconfigured.ImmediateKey)
	assert.Equal(t, payloadHash(topologyPath, "topology with two new blocks"), topology.Status.AppliedHash)
}

// A member whose ConfigMap is missing wrote nothing, so a reconfigure says nothing about it.
func TestGroup_MissingConfigMapIsNotReportedAsReconfigured(t *testing.T) {
	g := newTestGroup(t)
	require.NoError(t, g.client.Delete(context.Background(), g.getConfigMap(t, topologyName)))

	g.passWithReconfigure(t)

	topology := g.get(t, topologyName)
	assert.Nil(t, topology.Status.Reconfigured)
	assert.Empty(t, topology.Status.AppliedHash)
	filesWritten := meta.FindStatusCondition(topology.Status.Conditions, string(slurmv1alpha1.FilesWritten))
	require.NotNil(t, filesWritten)
	assert.Equal(t, slurmv1alpha1.ReasonNotFound, filesWritten.Reason)
	assert.Nil(t, reconfiguredCondition(topology))
	assert.Equal(t, "slurm-1", g.get(t, slurmConfigsName).Status.Reconfigured.ImmediateKey)
}

func payloadHash(path, data string) string {
	return jailedpayload.Hash(map[string]jailedpayload.File{
		path: {Data: []byte(data), Mode: slurmv1alpha1.DefaultMode},
	})
}

// prepareSlurmApiWithoutRestart expects a reconfigure that slurmctld accepts, after which the nodes
// cannot be listed anymore.
func prepareSlurmApiWithoutRestart(slurmapi *slurmapifake.MockClient) {
	nodeName := "node1"
	getNodes := slurmapi.
		On("SlurmV0044GetNodesWithResponse", anyContext, emptyGetNodesParams).
		Return(&v0044.SlurmV0044GetNodesResponse{
			HTTPResponse: &http.Response{StatusCode: http.StatusOK},
			JSON200: &v0044.V0044OpenapiNodesResp{
				Errors: &[]v0044.V0044OpenapiError{},
				Nodes: v0044.V0044Nodes{{
					Name: &nodeName,
					SlurmdStartTime: &v0044.V0044Uint64NoValStruct{
						Infinite: ptr.To(false), Number: ptr.To(int64(1)), Set: ptr.To(true),
					},
					State: &[]v0044.V0044NodeState{v0044.V0044NodeStateIDLE},
				}},
			},
		}, nil).
		Once()
	reconfigure := slurmapi.
		On("SlurmV0044GetReconfigureWithResponse", anyContext).
		Return(&v0044.SlurmV0044GetReconfigureResponse{
			HTTPResponse: &http.Response{StatusCode: http.StatusOK},
			JSON200:      &v0044.V0044OpenapiResp{Errors: &[]v0044.V0044OpenapiError{}},
		}, nil).
		Once()
	listAfter := slurmapi.
		On("SlurmV0044GetNodesWithResponse", anyContext, emptyGetNodesParams).
		Return(nil, errors.New("slurmrestd is down")).
		Once()
	mock.InOrder(getNodes, reconfigure, listAfter)
}

// prepareFailingSlurmApi expects a reconfigure that slurmrestd rejects.
func prepareFailingSlurmApi(slurmapi *slurmapifake.MockClient) {
	nodeName := "node1"
	slurmapi.
		On("SlurmV0044GetNodesWithResponse", anyContext, emptyGetNodesParams).
		Return(&v0044.SlurmV0044GetNodesResponse{
			HTTPResponse: &http.Response{StatusCode: http.StatusOK},
			JSON200: &v0044.V0044OpenapiNodesResp{
				Errors: &[]v0044.V0044OpenapiError{},
				Nodes: v0044.V0044Nodes{{
					Name: &nodeName,
					SlurmdStartTime: &v0044.V0044Uint64NoValStruct{
						Infinite: ptr.To(false), Number: ptr.To(int64(1)), Set: ptr.To(true),
					},
					State: &[]v0044.V0044NodeState{v0044.V0044NodeStateIDLE},
				}},
			},
		}, nil).
		Once()
	slurmapi.
		On("SlurmV0044GetReconfigureWithResponse", anyContext).
		Return(nil, errors.New("slurmrestd is down")).
		Once()
}
