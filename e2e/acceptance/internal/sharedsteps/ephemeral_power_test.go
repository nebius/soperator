package sharedsteps

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

func ephemeralTestPod(name, uid string, ready bool) corev1.Pod {
	pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, UID: k8stypes.UID("uid-" + uid)}}
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}
	return pod
}

func ephemeralTestObservation(states map[string]string, active []int32, pods ...corev1.Pod) ephemeralPowerObservation {
	observation := ephemeralPowerObservation{
		nodes: make(map[string]framework.SlurmNodeInfo),
		pods:  make(map[string]corev1.Pod),
	}
	observation.nodeSet.Metadata.Name = "worker-cpu"
	observation.nodeSet.Metadata.Generation = 3
	observation.powerState.Metadata.Name = "worker-cpu"
	observation.powerState.Metadata.Generation = 7
	observation.powerState.Spec.ActiveNodes = active
	observation.nodeSet.Status.AppliedPowerState = &kubeobjects.NodeSetAppliedPowerState{Generation: 7}
	observation.nodeSet.Status.Conditions = []metav1.Condition{{Type: "PowerStateReady", Status: metav1.ConditionTrue, ObservedGeneration: 3}}
	for name, state := range states {
		observation.nodes[name] = framework.SlurmNodeInfo{Name: name, State: state}
	}
	for _, pod := range pods {
		observation.pods[pod.Name] = pod
	}
	return observation
}

func TestEphemeralPoweredDownProblem(t *testing.T) {
	terminating := ephemeralTestPod("worker-cpu-0", "a", true)
	terminating.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	for _, tc := range []struct {
		name   string
		state  string
		active []int32
		pods   []corev1.Pod
		want   string
	}{
		{name: "powered down", state: "IDLE+CLOUD+POWERED_DOWN"},
		{name: "powering down", state: "IDLE+CLOUD+POWERING_DOWN", want: "expected IDLE+POWERED_DOWN"},
		{name: "down", state: "DOWN+CLOUD+POWERED_DOWN", want: "expected IDLE+POWERED_DOWN"},
		{name: "still active", state: "IDLE+CLOUD+POWERED_DOWN", active: []int32{0}, want: "is active in NodeSetPowerState"},
		{name: "terminating pod", state: "IDLE+CLOUD+POWERED_DOWN", pods: []corev1.Pod{terminating}, want: "still has pod worker-cpu-0"},
		{name: "missing node", want: "Slurm node worker-cpu-0 is missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			states := map[string]string{}
			if tc.state != "" {
				states["worker-cpu-0"] = tc.state
			}
			problem := ephemeralTestObservation(states, tc.active, tc.pods...).poweredDownProblem("worker-cpu-0")
			if tc.want == "" {
				assert.Empty(t, problem)
			} else {
				assert.Contains(t, problem, tc.want)
			}
		})
	}
}

func TestEphemeralInServiceProblem(t *testing.T) {
	for _, tc := range []struct {
		name        string
		state       string
		active      []int32
		pod         *corev1.Pod
		previousUID string
		want        string
	}{
		{name: "idle in a new pod", state: "IDLE+CLOUD", active: []int32{1}, pod: new(ephemeralTestPod("worker-cpu-1", "new", true)), previousUID: "uid-old"},
		{name: "running a job", state: "MIXED+CLOUD", active: []int32{1}, pod: new(ephemeralTestPod("worker-cpu-1", "new", true))},
		{name: "same pod", state: "IDLE+CLOUD", active: []int32{1}, pod: new(ephemeralTestPod("worker-cpu-1", "old", true)), previousUID: "uid-old",
			want: "still has the UID uid-old"},
		{name: "pod not ready", state: "IDLE+CLOUD", active: []int32{1}, pod: new(ephemeralTestPod("worker-cpu-1", "new", false)), want: "is not ready"},
		{name: "no pod", state: "IDLE+CLOUD", active: []int32{1}, want: "has no pod"},
		{name: "powering up", state: "IDLE+CLOUD+POWERING_UP", active: []int32{1}, want: "expected a powered-up healthy node"},
		{name: "still down", state: "DOWN+CLOUD", active: []int32{1}, want: "expected a powered-up healthy node"},
		{name: "not active", state: "IDLE+CLOUD", pod: new(ephemeralTestPod("worker-cpu-1", "new", true)), want: "is not active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pods []corev1.Pod
			if tc.pod != nil {
				pods = append(pods, *tc.pod)
			}
			observation := ephemeralTestObservation(map[string]string{"worker-cpu-1": tc.state}, tc.active, pods...)
			problem := observation.inServiceProblem("worker-cpu-1", k8stypes.UID(tc.previousUID))
			if tc.want == "" {
				assert.Empty(t, problem)
			} else {
				assert.Contains(t, problem, tc.want)
			}
		})
	}
}

func TestEphemeralPowerStateReadyProblem(t *testing.T) {
	ready := ephemeralTestObservation(nil, nil)
	assert.Empty(t, ready.powerStateReadyProblem())

	stalePowerState := ephemeralTestObservation(nil, nil)
	stalePowerState.powerState.Metadata.Generation = 8
	assert.Equal(t, "NodeSet worker-cpu applied NodeSetPowerState generation 7, current generation 8", stalePowerState.powerStateReadyProblem())

	staleNodeSet := ephemeralTestObservation(nil, nil)
	staleNodeSet.nodeSet.Metadata.Generation = 4
	assert.Equal(t, "NodeSet worker-cpu generation 4 has PowerStateReady=True for generation 3: : ", staleNodeSet.powerStateReadyProblem())

	notReady := ephemeralTestObservation(nil, nil)
	notReady.nodeSet.Status.Conditions[0].Status = metav1.ConditionFalse
	notReady.nodeSet.Status.Conditions[0].Reason = "Reconciling"
	assert.Contains(t, notReady.powerStateReadyProblem(), "PowerStateReady=False for generation 3: Reconciling")

	notApplied := ephemeralTestObservation(nil, nil)
	notApplied.nodeSet.Status.AppliedPowerState = nil
	assert.Equal(t, "NodeSet worker-cpu applied NodeSetPowerState generation 0, current generation 7", notApplied.powerStateReadyProblem())

	missing := ephemeralTestObservation(nil, nil)
	missing.nodeSet.Status.Conditions = nil
	assert.Equal(t, "NodeSet worker-cpu has no PowerStateReady condition", missing.powerStateReadyProblem())
}

func TestPendingJobProblem(t *testing.T) {
	poweredDown := framework.SlurmNodeInfo{Name: "worker-cpu-0", State: "IDLE+CLOUD+POWERED_DOWN"}
	assert.Empty(t, pendingJobProblem(framework.SlurmJobInfo{ID: "1", QueueState: "PENDING"}, []framework.SlurmNodeInfo{poweredDown}))
	assert.Contains(t, pendingJobProblem(framework.SlurmJobInfo{ID: "1", QueueState: "RUNNING"}, []framework.SlurmNodeInfo{poweredDown}),
		`queue state "RUNNING"`)
	assert.Contains(t, pendingJobProblem(framework.SlurmJobInfo{ID: "1"}, []framework.SlurmNodeInfo{poweredDown}), `queue state ""`,
		"a rejected or finished job is not pending")
	assert.Contains(t, pendingJobProblem(framework.SlurmJobInfo{ID: "1", QueueState: "PENDING"},
		[]framework.SlurmNodeInfo{{Name: "worker-cpu-0", State: "IDLE+CLOUD+POWERED_DOWN+POWERING_UP"}}), "expected it to stay POWERED_DOWN")
	assert.NotEmpty(t, pendingJobProblem(framework.SlurmJobInfo{ID: "1", QueueState: "PENDING"},
		[]framework.SlurmNodeInfo{{Name: "worker-cpu-0", State: "IDLE+CLOUD"}}))
}

func TestDrainedForPowerDownProblem(t *testing.T) {
	assert.Empty(t, drainedForPowerDownProblem(framework.SlurmNodeInfo{Name: "w", State: "MIXED+CLOUD+DRAIN+POWER_DOWN"}))
	assert.Empty(t, drainedForPowerDownProblem(framework.SlurmNodeInfo{Name: "w", State: "ALLOCATED+CLOUD+DRAIN+POWER_DOWN"}))
	for _, state := range []string{
		"MIXED+CLOUD",
		"MIXED+CLOUD+DRAIN",
		"IDLE+CLOUD+DRAIN+POWER_DOWN",
		"MIXED+CLOUD+DRAIN+POWERING_DOWN",
	} {
		assert.NotEmpty(t, drainedForPowerDownProblem(framework.SlurmNodeInfo{Name: "w", State: state}), state)
	}
}

func TestClaimRetentionProblem(t *testing.T) {
	var sts kubeobjects.KruiseStatefulSet
	sts.Spec.VolumeClaimTemplates = make([]struct {
		Metadata kubeobjects.ObjectMeta `json:"metadata"`
	}, 2)
	sts.Spec.VolumeClaimTemplates[0].Metadata.Name = "local-disk"
	sts.Spec.VolumeClaimTemplates[1].Metadata.Name = "image-storage"
	names := workerClaimNames(sts, []string{"worker-cpu-0", "worker-cpu-1"})
	assert.Equal(t, []string{"local-disk-worker-cpu-0", "image-storage-worker-cpu-0", "local-disk-worker-cpu-1", "image-storage-worker-cpu-1"}, names)

	retainAll := map[string]bool{}
	for _, name := range names {
		retainAll[name] = true
	}
	withPolicy := func(whenScaled string) kubeobjects.KruiseStatefulSet {
		policy := sts
		policy.Spec.PersistentVolumeClaimRetentionPolicy = &struct {
			WhenScaled string `json:"whenScaled"`
		}{WhenScaled: whenScaled}
		return policy
	}

	require.NoError(t, claimRetentionProblem(withPolicy("Delete"), names, map[string]bool{}))
	require.ErrorContains(t, claimRetentionProblem(withPolicy("Delete"), names, map[string]bool{"local-disk-worker-cpu-1": false}),
		"PVC local-disk-worker-cpu-1 still exists", "a PVC being deleted is still there")
	require.NoError(t, claimRetentionProblem(withPolicy("Retain"), names, retainAll))
	require.ErrorContains(t, claimRetentionProblem(withPolicy("Retain"), names, map[string]bool{"local-disk-worker-cpu-0": true}),
		"PVC image-storage-worker-cpu-0 is missing")
	require.NoError(t, claimRetentionProblem(sts, names, retainAll), "Kruise defaults an unset policy to Retain")
	assert.Empty(t, workerClaimNames(kubeobjects.KruiseStatefulSet{}, []string{"worker-cpu-0"}))
}

func TestNodeConfigAndSuspendTimeProblems(t *testing.T) {
	on := kubeobjects.NodeSetNodeConfig{AutoResume: new(true), AutoSuspendSeconds: new(int32(0))}
	off := kubeobjects.NodeSetNodeConfig{AutoResume: new(false)}
	assert.Empty(t, nodeConfigProblem(on, on))
	assert.Equal(t, "has nodeConfig autoResume=false autoSuspendSeconds=unset, expected autoResume=true autoSuspendSeconds=0",
		nodeConfigProblem(off, on))
	assert.NotEmpty(t, nodeConfigProblem(kubeobjects.NodeSetNodeConfig{AutoResume: new(true)}, on), "an unset autoSuspendSeconds is not 0")

	nodes := []framework.SlurmNodeInfo{{Name: "worker-cpu-0", SuspendTime: "0"}, {Name: "worker-cpu-1", SuspendTime: "INFINITE"}}
	assert.Empty(t, suspendTimeProblem(nodes, map[string]string{"worker-cpu-0": "0", "worker-cpu-1": "INFINITE"}))
	assert.Equal(t, `Slurm node worker-cpu-1 has SuspendTime="INFINITE", expected "0"`,
		suspendTimeProblem(nodes, map[string]string{"worker-cpu-0": "0", "worker-cpu-1": "0"}))
}

func TestPickNodeSetChoosesByPowerManagement(t *testing.T) {
	nodeSet := func(name string, replicas int32, ephemeral bool, autoResume *bool, autoSuspendSeconds *int32) kubeobjects.NodeSet {
		var result kubeobjects.NodeSet
		result.Metadata.Name = name
		result.Spec.Replicas = replicas
		result.Spec.EphemeralNodes = new(ephemeral)
		result.Spec.NodeConfig = kubeobjects.NodeSetNodeConfig{AutoResume: autoResume, AutoSuspendSeconds: autoSuspendSeconds}
		return result
	}
	nodeSets := []kubeobjects.NodeSet{
		nodeSet("a-static", 2, false, new(false), nil),
		nodeSet("b-auto-resume", 2, true, nil, nil),
		nodeSet("c-own-suspend-time", 2, true, new(false), new(int32(60))),
		nodeSet("d-empty", 0, true, new(false), nil),
		nodeSet("e-manual", 3, true, new(false), nil),
	}

	manual, found := pickNodeSet(nodeSets, isManualPowerNodeSet)
	require.True(t, found)
	assert.Equal(t, "e-manual", manual.Metadata.Name, "AutoResume is on when unset, and an own SuspendTime is automatic")
	assert.Equal(t, []string{"e-manual-0", "e-manual-1", "e-manual-2"}, nodeSetWorkerNames(manual))

	ephemeral, found := pickNodeSet(nodeSets, isEphemeralNodeSet)
	require.True(t, found)
	assert.Equal(t, "b-auto-resume", ephemeral.Metadata.Name)

	_, found = pickNodeSet(nodeSets[:1], isEphemeralNodeSet)
	assert.False(t, found)
}

// restoreTestRuntime simulates Slurm for restorePoweredUpWorkers: a power up returns a node to service.
type restoreTestRuntime struct {
	framework.Runtime
	states   map[string]string
	reasons  map[string]string
	commands []string
}

func (r *restoreTestRuntime) Controller() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.commands = append(r.commands, command)
		switch {
		case strings.HasPrefix(command, "scontrol -o show node "):
			var lines []string
			names := strings.Split(strings.Trim(strings.TrimPrefix(command, "scontrol -o show node "), "'"), ",")
			for _, name := range names {
				lines = append(lines, fmt.Sprintf("NodeName=%s State=%s Reason=%s", name, r.states[name], r.reasons[name]))
			}
			return strings.Join(lines, "\n"), nil
		case strings.HasPrefix(command, "'scontrol' 'update' "):
			name := strings.Trim(strings.TrimPrefix(strings.Fields(command)[2], "'nodename="), "'")
			r.states[name] = strings.Replace(r.states[name], "+DRAIN", "", 1)
			return "", nil
		case strings.HasPrefix(command, "scontrol power up "):
			for name := range strings.SplitSeq(strings.Trim(strings.TrimPrefix(command, "scontrol power up "), "'"), ",") {
				r.states[name] = "IDLE+CLOUD"
			}
			return "", nil
		}
		return "", fmt.Errorf("unexpected command %q", command)
	})
}

func (r *restoreTestRuntime) WaitFor(ctx context.Context, _ string, _, _ time.Duration, condition func(context.Context) (bool, error)) error {
	done, err := condition(ctx)
	if err == nil && !done {
		err = errors.New("condition is not met")
	}
	return err
}

func (r *restoreTestRuntime) Logf(string, ...any) {}

func TestRestorePoweredUpWorkers(t *testing.T) {
	runtime := &restoreTestRuntime{
		states: map[string]string{
			"worker-cpu-0": "IDLE+CLOUD+DRAIN+POWERED_DOWN",
			"worker-cpu-1": "DOWN+CLOUD+POWERED_DOWN",
			"worker-cpu-2": "IDLE+CLOUD",
		},
		reasons: map[string]string{"worker-cpu-0": ephemeralPowerReason, "worker-cpu-1": ephemeralPowerReason},
	}
	workers := []string{"worker-cpu-0", "worker-cpu-1", "worker-cpu-2"}

	require.NoError(t, restorePoweredUpWorkers(t.Context(), runtime, framework.NewSlurmClient(runtime), workers))
	assert.Contains(t, runtime.commands, "'scontrol' 'update' 'nodename=worker-cpu-0' 'state=RESUME'", "the scenario's drain is resumed")
	assert.NotContains(t, runtime.commands, "'scontrol' 'update' 'nodename=worker-cpu-1' 'state=RESUME'",
		"a powered down node marked down returns to service when it powers up")
	assert.Contains(t, runtime.commands, "scontrol power up 'worker-cpu-0,worker-cpu-1'")
	assert.False(t, slices.ContainsFunc(runtime.commands, func(command string) bool {
		return strings.Contains(command, "worker-cpu-2'") &&
			!strings.HasPrefix(command, "scontrol -o show node")
	}), "a worker in service is left alone")
}

func TestRestorePoweredUpWorkersLeavesFaultsSetOutsideTheScenario(t *testing.T) {
	runtime := &restoreTestRuntime{
		states: map[string]string{
			"worker-cpu-0": "IDLE+CLOUD+DRAIN",
			"worker-cpu-1": "DOWN+CLOUD+POWERED_DOWN",
			"worker-cpu-2": "IDLE+CLOUD+DRAIN+POWERED_DOWN",
		},
		reasons: map[string]string{
			"worker-cpu-0": "health check failed",
			"worker-cpu-1": "ResumeTimeout reached",
			"worker-cpu-2": "POWER_DOWN_ASAP",
		},
	}

	err := restorePoweredUpWorkers(t.Context(), runtime, framework.NewSlurmClient(runtime), []string{"worker-cpu-0", "worker-cpu-1", "worker-cpu-2"})
	require.ErrorContains(t, err, `Slurm node worker-cpu-0 has state=IDLE+CLOUD+DRAIN reason="health check failed" set outside the scenario`)
	require.ErrorContains(t, err, `Slurm node worker-cpu-1 has state=DOWN+CLOUD+POWERED_DOWN reason="ResumeTimeout reached" set outside the scenario`)
	assert.Equal(t, "IDLE+CLOUD+DRAIN", runtime.states["worker-cpu-0"], "a foreign drain is not resumed")
	assert.Equal(t, "DOWN+CLOUD+POWERED_DOWN", runtime.states["worker-cpu-1"],
		"a worker down for another reason is not powered up, which would return it to service")
	assert.Equal(t, "IDLE+CLOUD", runtime.states["worker-cpu-2"], "Slurm's drain for a power down asap belongs to the scenario")
	assert.Contains(t, runtime.commands, "'scontrol' 'update' 'nodename=worker-cpu-2' 'state=RESUME'")
	assert.Contains(t, runtime.commands, "scontrol power up 'worker-cpu-2'")
}

type pendingJobTimeoutRuntime struct {
	framework.Runtime
	timeout time.Duration
}

func (r *pendingJobTimeoutRuntime) WaitFor(_ context.Context, _ string, timeout, _ time.Duration, _ func(context.Context) (bool, error)) error {
	r.timeout = timeout
	return nil
}

func TestWaitForPendingJobLeavesRoomForASlowPoll(t *testing.T) {
	runtime := &pendingJobTimeoutRuntime{}
	require.NoError(t, waitForPendingJob(t.Context(), runtime, nil, "1", []string{"worker-cpu-0"}))
	assert.GreaterOrEqual(t, runtime.timeout-ephemeralPendingWindow, 2*time.Minute,
		"a poll that retries its reads after the window must still finish before the timeout")
}

func TestRestorePoweredUpWorkersWaitsForPowerDown(t *testing.T) {
	runtime := &restoreTestRuntime{states: map[string]string{"worker-cpu-0": "IDLE+CLOUD+POWERING_DOWN"}}

	err := restorePoweredUpWorkers(t.Context(), runtime, framework.NewSlurmClient(runtime), []string{"worker-cpu-0"})
	require.Error(t, err)
	assert.Equal(t, []string{"scontrol -o show node 'worker-cpu-0'"}, runtime.commands,
		"Slurm ignores a power up while the node powers down")
}

type ephemeralSkipRuntime struct {
	framework.Runtime
	exec *nodeSetHelperExec
	logs []string
}

func (r *ephemeralSkipRuntime) Kubectl() framework.ArgsScope { return r.exec.Kubectl() }
func (r *ephemeralSkipRuntime) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func TestEphemeralPowerScenariosSkipWithoutAFittingNodeSet(t *testing.T) {
	const listNodeSets = "get\x00nodesets\x00-n\x00soperator\x00-o\x00json"
	static := `{"metadata":{"name":"worker","namespace":"soperator"},"spec":{"replicas":2}}`
	autoResume := `{"metadata":{"name":"worker-cpu","namespace":"soperator"},"spec":{"replicas":2,"ephemeralNodes":true}}`
	info := &framework.ClusterInfo{SlurmClusterName: "soperator"}

	runtime := &ephemeralSkipRuntime{exec: &nodeSetHelperExec{outputs: map[string]string{
		listNodeSets: `{"items":[` + static + `,` + autoResume + `]}`,
	}}}
	manual := NewEphemeralManualPower(info, runtime, nil, framework.NewKubectlClient(runtime), nil)
	ctx, err := manual.reserveNodeSetInScope(t.Context())
	require.ErrorIs(t, err, godog.ErrSkip, "an ephemeral NodeSet with AutoResume on is not manual")
	assert.True(t, framework.HasWorkerReservation(ctx), "the sequential suite has no ownership scope, so the step opens one")

	runtime.exec.outputs[listNodeSets] = `{"items":[` + static + `]}`
	automatic := NewEphemeralAutoPower(info, runtime, nil, framework.NewKubectlClient(runtime))
	require.ErrorIs(t, automatic.selectNodeSet(t.Context()), godog.ErrSkip)
	assert.Len(t, runtime.logs, 2, "each skip explains itself")

	automatic.CleanupAndReset(t.Context())
	manual.CleanupAndReset(t.Context())
}
