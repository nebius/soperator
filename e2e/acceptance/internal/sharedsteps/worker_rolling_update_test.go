package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

type rolloutPollRuntime struct{ framework.Runtime }

type maintenancePatchRuntime struct {
	framework.Runtime
	kubectl framework.ArgsScope
}

func (r maintenancePatchRuntime) Kubectl() framework.ArgsScope { return r.kubectl }

func TestTriggerNodeMaintenanceUsesScopedStrategicStatusPatch(t *testing.T) {
	for _, originalStep := range []bool{false, true} {
		t.Run(fmt.Sprintf("original step=%t", originalStep), func(t *testing.T) {
			var calls [][]string
			runtime := maintenancePatchRuntime{kubectl: framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
				require.NoError(t, ctx.Err())
				calls = append(calls, args)
				return "", nil
			})}
			var err error
			if originalStep {
				steps := NodeReplacement{runtime: runtime, original: framework.WorkerReplacementSnapshot{
					NodeName: "selected-host", InstanceID: "different-instance-id",
				}}
				err = steps.aMaintenanceEventIsTriggeredForThatNode(t.Context())
			} else {
				err = triggerNodeMaintenance(t.Context(), runtime, "selected-host")
			}
			require.NoError(t, err)
			require.Len(t, calls, 1)
			require.Len(t, calls[0], 7)
			assert.Equal(t, []string{"patch", "node", "selected-host", "--subresource=status", "--type=strategic", "-p"}, calls[0][:6])
			var patch map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(calls[0][6]), &patch))
			require.Len(t, patch, 1, "the patch must modify only status")
			var status corev1.NodeStatus
			require.NoError(t, json.Unmarshal(patch["status"], &status))
			require.Len(t, status.Conditions, 1, "strategic merging must preserve unrelated condition types")
			condition := status.Conditions[0]
			assert.Equal(t, corev1.NodeConditionType("NebiusComputeMaintenanceScheduled"), condition.Type)
			assert.Equal(t, corev1.ConditionTrue, condition.Status)
			assert.Equal(t, "AcceptanceTest", condition.Reason)
			var message map[string]any
			require.NoError(t, json.Unmarshal([]byte(condition.Message), &message), "Mk8s decodes the message as JSON")
			assert.NotContains(t, message, "nvlInstanceGroupID", "Mk8s must ignore the test event")
			assert.WithinDuration(t, time.Now().UTC(), condition.LastTransitionTime.Time, time.Second)
		})
	}
}

func TestTriggerNodeMaintenancePropagatesPatchFailure(t *testing.T) {
	patchErr := errors.New("target context denied patch")
	runtime := maintenancePatchRuntime{kubectl: framework.NewArgsScope(func(context.Context, ...string) (string, error) {
		return "", patchErr
	})}
	err := triggerNodeMaintenance(t.Context(), runtime, "selected-host")
	assert.ErrorIs(t, err, patchErr)
	assert.ErrorContains(t, err, "patch maintenance condition")
}

type rolloutJobRuntime struct {
	rolloutPollRuntime
	submission      string
	submissions     []string
	submissionError error
}

type rolloutCleanupRuntime struct {
	framework.Runtime
	commands framework.CommandScope
	kube     framework.ArgsScope
	waits    []string
	logs     []string
}

type rolloutCleanupArgsScope struct{ framework.ArgsScope }

func (s rolloutCleanupArgsScope) RunWithDefaultRetry(ctx context.Context, args ...string) (string, error) {
	return s.Run(ctx, args...)
}

func (r *rolloutCleanupRuntime) Jail() framework.CommandScope       { return r.commands }
func (r *rolloutCleanupRuntime) Controller() framework.CommandScope { return r.commands }
func (r *rolloutCleanupRuntime) Kubectl() framework.ArgsScope       { return r.kube }
func (r *rolloutCleanupRuntime) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}
func (r *rolloutCleanupRuntime) WaitFor(ctx context.Context, description string, timeout, interval time.Duration, condition func(context.Context) (bool, error)) error {
	r.waits = append(r.waits, description)
	return (&rolloutPollRuntime{}).WaitFor(ctx, description, timeout, interval, condition)
}

func TestWorkerRolloutCleanupCancelsJobsAfterScenarioCancellation(t *testing.T) {
	for _, id := range []string{"123", ""} {
		t.Run("job ID "+id, func(t *testing.T) {
			var calls []string
			runtime := &rolloutCleanupRuntime{commands: framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
				require.NoError(t, ctx.Err(), "cleanup must still stop jobs and remove gates after scenario cancellation")
				deadline, bounded := ctx.Deadline()
				require.True(t, bounded)
				assert.WithinDuration(t, time.Now().Add(workerRolloutCleanupTimeout), deadline, time.Second)
				calls = append(calls, command)
				return "", nil
			})}
			steps := WorkerRollingUpdate{runtime: runtime, slurm: framework.NewSlurmClient(runtime),
				targets: []*workerRolloutTarget{{replacement: NewNodeReplacement(runtime, nil, nil),
					job: workerRolloutJob{job: framework.SbatchJob{ID: id, JobName: "owned-rollout"}, releasePath: "/scenario/release"}}}}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			steps.CleanupAndReset(ctx)
			cancellation := "scancel --name='owned-rollout'"
			if id != "" {
				cancellation = "scancel '123'"
			}
			query := "squeue -h --name='owned-rollout' -o '%i'"
			if id != "" {
				query = "squeue -h -j '123' -o '%T'"
			}
			assert.Equal(t, []string{cancellation, "rm -f -- '/scenario/release'", query}, calls)
			assert.Empty(t, steps.targets)
		})
	}
}

func TestWorkerRolloutCleanupCancelsBothWorkerJobs(t *testing.T) {
	var calls []string
	runtime := &rolloutCleanupRuntime{commands: framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
		require.NoError(t, ctx.Err())
		calls = append(calls, command)
		return "", nil
	})}
	steps := WorkerRollingUpdate{runtime: runtime, slurm: framework.NewSlurmClient(runtime), targets: []*workerRolloutTarget{
		{replacement: NewNodeReplacement(runtime, nil, nil), job: workerRolloutJob{job: framework.SbatchJob{ID: "123"}, releasePath: "/scenario/first.release"}},
		{replacement: NewNodeReplacement(runtime, nil, nil), job: workerRolloutJob{job: framework.SbatchJob{JobName: "second-owned-job"}, releasePath: "/scenario/second.release"}},
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	steps.CleanupAndReset(ctx)
	assert.Equal(t, []string{"scancel '123'", "rm -f -- '/scenario/first.release'",
		"scancel --name='second-owned-job'", "rm -f -- '/scenario/second.release'",
		"squeue -h -j '123' -o '%T'", "squeue -h --name='second-owned-job' -o '%i'"}, calls)
	assert.Empty(t, steps.targets)
}

func TestWorkerRolloutCleanupWaitsForLostSubmissionAndLogsJobsThatRemain(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		t.Run(fmt.Sprintf("stuck=%t", stuck), func(t *testing.T) {
			queries := 0
			runtime := &rolloutCleanupRuntime{}
			runtime.commands = framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
				if strings.HasPrefix(command, "squeue ") {
					queries++
					if stuck || queries == 1 {
						return "123", nil
					}
				}
				return "", nil
			})
			steps := WorkerRollingUpdate{runtime: runtime, slurm: framework.NewSlurmClient(runtime), targets: []*workerRolloutTarget{
				{job: workerRolloutJob{job: framework.SbatchJob{JobName: "unique-scenario-worker-0"}}},
			}}
			steps.CleanupAndReset(t.Context())
			if stuck {
				require.Len(t, runtime.logs, 1)
				assert.Contains(t, runtime.logs[0], "name=unique-scenario-worker-0")
				assert.Contains(t, runtime.logs[0], "still queued: 123")
			} else {
				assert.Equal(t, 2, queries, "an acknowledged scancel does not prove the lost job has stopped")
				assert.Empty(t, runtime.logs)
			}
			assert.Empty(t, steps.targets)
		})
	}
}

func TestWorkerRolloutCleanupSettlesCurrentTemplate(t *testing.T) {
	for _, annotation := range []string{"requested", "rejected", "external"} {
		t.Run(annotation, func(t *testing.T) {
			runtime := &rolloutCleanupRuntime{}
			current := kubeobjects.NodeSet{
				Metadata: kubeobjects.ObjectMeta{Name: "worker", Namespace: framework.SoperatorNamespace},
				Spec:     kubeobjects.NodeSetSpec{Replicas: 1, WorkerAnnotations: map[string]string{workerRolloutAnnotationKey: annotation}},
				Status:   kubeobjects.NodeSetStatus{Phase: kubeobjects.NodeSetPhaseReady, Replicas: 1},
			}
			pod := readyWorkerPod("worker-0", "old-pod", map[string]string{workerRolloutAnnotationKey: "rejected"})
			pod.Spec.NodeName = "host-0"
			reads := 0
			runtime.kube = framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
				require.NoError(t, ctx.Err())
				var object any
				switch args[1] {
				case "nodeset":
					object = current
				case "pods":
					reads++
					object = corev1.PodList{Items: []corev1.Pod{*pod.DeepCopy()}}
					pod.UID = "new-pod"
					pod.Annotations[workerRolloutAnnotationKey] = annotation
				case "nodes":
					object = corev1.NodeList{Items: []corev1.Node{readyWorkerMK8sHost("host-0", "group-1")}}
				default:
					return "", fmt.Errorf("unexpected kubectl command %v", args)
				}
				data, err := json.Marshal(object)
				return string(data), err
			})
			runtime.commands = framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
				switch command {
				case "scontrol -o show node 'worker-0'":
					return "NodeName=worker-0 State=IDLE CPUAlloc=0", nil
				default:
					return "", fmt.Errorf("unexpected Slurm command %s", command)
				}
			})
			steps := WorkerRollingUpdate{
				runtime: runtime, kubectl: framework.NewKubectlClient(runtime), slurm: framework.NewSlurmClient(runtime),
				nodeSet: current, annotationValue: "requested", initialPods: map[string]workerPodSnapshot{"worker-0": {UID: "old-pod"}},
			}
			steps.nodeSet.Spec.WorkerAnnotations = map[string]string{workerRolloutAnnotationKey: "rejected"}
			steps.CleanupAndReset(t.Context())
			if annotation == "rejected" {
				assert.Equal(t, 1, reads, "a rejected patch already has a healthy baseline")
			} else {
				assert.Equal(t, 2, reads, "cleanup must settle the installed template rather than replay failed assertions")
			}
			if annotation == "external" {
				require.Len(t, runtime.logs, 1)
				assert.Contains(t, runtime.logs[0], "changed externally")
			} else {
				assert.Empty(t, runtime.logs)
			}
			waits := len(runtime.waits)
			steps.CleanupAndReset(t.Context())
			assert.Len(t, runtime.waits, waits, "reset cleanup must perform no additional polling")
			assert.Empty(t, steps.annotationValue)
			assert.Equal(t, kubeobjects.NodeSet{}, steps.nodeSet)
		})
	}
}

func TestWorkerRolloutCleanupSettlesPartiallyRestartedDaemonSets(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		t.Run(fmt.Sprintf("accepted restart response lost=%t", accepted), func(t *testing.T) {
			runtime := &rolloutCleanupRuntime{}
			daemonSet := appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "system-worker", Generation: 3},
				Status: appsv1.DaemonSetStatus{ObservedGeneration: 3, DesiredNumberScheduled: 1, UpdatedNumberScheduled: 1, NumberAvailable: 1}}
			reads := 0
			runtime.kube = rolloutCleanupArgsScope{framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
				if args[0] == "rollout" {
					if accepted {
						daemonSet.Generation = 4
						daemonSet.Status.UpdatedNumberScheduled = 0
					}
					return "", fmt.Errorf("restart response lost")
				}
				reads++
				data, err := json.Marshal(appsv1.DaemonSetList{Items: []appsv1.DaemonSet{daemonSet}})
				if reads > 1 {
					daemonSet.Status.ObservedGeneration = daemonSet.Generation
					daemonSet.Status.UpdatedNumberScheduled = 1
				}
				return string(data), err
			})}
			steps := WorkerRollingUpdate{runtime: runtime, kubectl: framework.NewKubectlClient(runtime)}
			require.ErrorContains(t, steps.restartSystemDaemonSets(t.Context()), "restart response lost")
			assert.Equal(t, []string{"system-worker"}, steps.restartedDaemonSets, "record restart ownership before its response")
			steps.CleanupAndReset(t.Context())
			if accepted {
				assert.Equal(t, 3, reads, "wait for the accepted restart's current generation to converge")
			} else {
				assert.Equal(t, 2, reads, "do not require a generation increase after a rejected restart")
			}
			assert.Empty(t, runtime.logs)
			assert.Empty(t, steps.restartedDaemonSets)
			steps.CleanupAndReset(t.Context())
			assert.Len(t, runtime.waits, 1)
		})
	}
}

type rolloutWorkersRuntime struct {
	framework.Runtime
	nodeSet              kubeobjects.NodeSet
	nodeSets             []kubeobjects.NodeSet
	active               []int32
	pods                 []corev1.Pod
	podsByNodeSet        map[string][]corev1.Pod
	nodes                []corev1.Node
	kubeResponses        map[string]string
	instanceIDs          map[string]string
	states               map[string]string
	suspendTimes         map[string]string
	submissions          []string
	local                func(...string) (string, error)
	afterKubeRead        func(...string)
	calls                []string
	lease, reservedNodes string
}

func readyWorkerPod(name string, uid types.UID, annotations map[string]string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: uid, Annotations: annotations},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
}

func TestWorkerRolloutCandidateProblem(t *testing.T) {
	ready := kubeobjects.NodeSet{
		Spec: kubeobjects.NodeSetSpec{
			ClusterName:    "soperator",
			Replicas:       2,
			GPU:            kubeobjects.NodeSetGPUSpec{Enabled: true},
			UpdateStrategy: kubeobjects.NodeSetUpdateStrategySlurmAwareRollingUpdate,
		},
		Status: kubeobjects.NodeSetStatus{Phase: kubeobjects.NodeSetPhaseReady, Replicas: 2},
	}
	assert.Empty(t, workerRolloutCandidateProblem(ready, "soperator", 2))

	tests := []struct {
		name   string
		mutate func(*kubeobjects.NodeSet)
		want   string
	}{
		{"other cluster", func(n *kubeobjects.NodeSet) { n.Spec.ClusterName = "other" }, "belongs to another cluster"},
		{"cpu", func(n *kubeobjects.NodeSet) { n.Spec.GPU.Enabled = false }, ""},
		{"strategy omitted", func(n *kubeobjects.NodeSet) { n.Spec.UpdateStrategy = "" }, `updateStrategy=""`},
		{"kruise rolling update", func(n *kubeobjects.NodeSet) { n.Spec.UpdateStrategy = "rollingUpdate" }, `updateStrategy="rollingUpdate"`},
		{"ephemeral", func(n *kubeobjects.NodeSet) { n.Spec.EphemeralNodes = new(true) }, ""},
		{"no replicas", func(n *kubeobjects.NodeSet) { n.Spec.Replicas = 0 }, "no replicas"},
		{"not ready", func(n *kubeobjects.NodeSet) { n.Status.Replicas = 1 }, "phase=Ready ready=1/2"},
		{"provisioning", func(n *kubeobjects.NodeSet) { n.Status.Phase = "Provisioning" }, "phase=Provisioning ready=2/2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodeSet := ready
			tt.mutate(&nodeSet)
			assert.Equal(t, tt.want, workerRolloutCandidateProblem(nodeSet, "soperator", 2))
		})
	}
}

func TestDaemonSetRolledOut(t *testing.T) {
	rolled := appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Generation: 3},
		Status: appsv1.DaemonSetStatus{
			ObservedGeneration:     3,
			DesiredNumberScheduled: 4,
			UpdatedNumberScheduled: 4,
			NumberAvailable:        4,
		},
	}
	assert.True(t, daemonSetRolledOut(rolled, 2))

	tests := []struct {
		name   string
		mutate func(*appsv1.DaemonSet)
	}{
		{"generation not bumped", func(d *appsv1.DaemonSet) { d.Generation = 2 }},
		{"status lags", func(d *appsv1.DaemonSet) { d.Status.ObservedGeneration = 2 }},
		{"not all updated", func(d *appsv1.DaemonSet) { d.Status.UpdatedNumberScheduled = 3 }},
		{"not all available", func(d *appsv1.DaemonSet) { d.Status.NumberAvailable = 3 }},
		{"unavailable pods", func(d *appsv1.DaemonSet) { d.Status.NumberUnavailable = 1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			daemonSet := rolled
			tt.mutate(&daemonSet)
			assert.False(t, daemonSetRolledOut(daemonSet, 2))
		})
	}
}

func TestWorkerRolloutRestartWaitsForDaemonSetGenerationAndReadiness(t *testing.T) {
	runtime := &rolloutCleanupRuntime{}
	daemonSet := appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "system-worker", Generation: 3},
		Status: appsv1.DaemonSetStatus{ObservedGeneration: 3, DesiredNumberScheduled: 1, UpdatedNumberScheduled: 1, NumberAvailable: 1}}
	reads, restarts := 0, 0
	runtime.kube = framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
		if args[0] == "rollout" {
			assert.Equal(t, []string{"rollout", "restart", "daemonset", "system-worker", "-n", framework.SoperatorSystemNamespace}, args)
			restarts++
			daemonSet.Generation++
			daemonSet.Status.UpdatedNumberScheduled = 0
			return "", nil
		}
		assert.Equal(t, []string{"get", "daemonsets", "-n", framework.SoperatorSystemNamespace, "-o", "json"}, args,
			"the restart step should inspect DaemonSet rollout status")
		reads++
		if reads == 3 {
			daemonSet.Status.ObservedGeneration = daemonSet.Generation
		}
		if reads == 4 {
			daemonSet.Status.UpdatedNumberScheduled = 1
		}
		data, err := json.Marshal(appsv1.DaemonSetList{Items: []appsv1.DaemonSet{daemonSet}})
		return string(data), err
	})
	steps := WorkerRollingUpdate{runtime: runtime, kubectl: framework.NewKubectlClient(runtime),
		initialPods: map[string]workerPodSnapshot{"worker-0": {UID: "original", NodeName: "original-host"}}}
	require.NoError(t, steps.restartSystemDaemonSets(t.Context()))
	assert.Equal(t, 1, restarts)
	assert.Equal(t, 4, reads, "wait for the new generation to be observed and every scheduled Pod updated")
}

func TestRolloutJobsRequireSuccessfulTerminalRecordsWithoutKubernetesQueries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		jobID string
		state string
		exit  string
		want  string
	}{
		{name: "completed with unknown restart metadata", jobID: "7", state: "COMPLETED", exit: "0:0"},
		{name: "first job failed", jobID: "6", state: "NODE_FAIL", exit: "0:0", want: "state=NODE_FAIL"},
		{name: "second job cancelled", jobID: "7", state: "CANCELLED by 0", exit: "0:15", want: "state=CANCELLED by 0"},
		{name: "completed with nonzero exit", jobID: "7", state: "COMPLETED", exit: "1:0", want: "exit_code=1:0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var released []string
			var accounted []string
			runtime := &rolloutCleanupRuntime{}
			runtime.kube = framework.NewArgsScope(func(context.Context, ...string) (string, error) {
				t.Fatal("job completion must not depend on current worker Pods or Kubernetes handoff state")
				return "", nil
			})
			runtime.commands = framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
				if strings.HasPrefix(command, "touch -- ") {
					released = append(released, command)
					return "", nil
				}
				require.Len(t, released, 2, "release both job gates before waiting for completion")
				switch {
				case strings.HasPrefix(command, "squeue "):
					return "", nil
				case strings.HasPrefix(command, "sacct "):
					id := "6"
					if strings.Contains(command, "'7'") {
						id = "7"
					}
					accounted = append(accounted, id)
					if id == tc.jobID {
						return id + "|" + tc.state + "|" + tc.exit + "|None|", nil
					}
					return id + "|COMPLETED|0:0|None|", nil
				case strings.HasPrefix(command, "scontrol -o show job "):
					return "", nil
				default:
					return "", fmt.Errorf("unexpected completion command: %s", command)
				}
			})
			steps := WorkerRollingUpdate{runtime: runtime, slurm: framework.NewSlurmClient(runtime),
				initialPods: map[string]workerPodSnapshot{"worker-0": {UID: "original-0"}, "worker-1": {UID: "original-1"}},
				targets: []*workerRolloutTarget{
					{worker: framework.WorkerInfo{Name: "worker-0"}, job: workerRolloutJob{job: framework.SbatchJob{ID: "6"}, releasePath: "/scenario/first.release"}},
					{worker: framework.WorkerInfo{Name: "worker-1"}, job: workerRolloutJob{job: framework.SbatchJob{ID: "7"}, releasePath: "/scenario/second.release"}},
				}}
			err := steps.finishRolloutJobs(t.Context())
			if tc.want == "" {
				require.NoError(t, err)
				assert.Contains(t, accounted, "6")
				assert.Contains(t, accounted, "7")
			} else {
				require.ErrorContains(t, err, tc.want)
			}
			assert.Equal(t, []string{"touch -- '/scenario/first.release'", "touch -- '/scenario/second.release'"}, released)
		})
	}
}

func TestRolloutIdleStepObservesOnlySelectedSlurmNodes(t *testing.T) {
	runtime := &rolloutCleanupRuntime{}
	runtime.kube = framework.NewArgsScope(func(context.Context, ...string) (string, error) {
		t.Fatal("the IDLE assertion must not inspect Kubernetes placement or handoff labels")
		return "", nil
	})
	reads := 0
	runtime.commands = framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		assert.Equal(t, "scontrol -o show node 'worker-3,worker-8'", command)
		reads++
		state := "ALLOCATED"
		if reads > 1 {
			state = "IDLE+CLOUD"
		}
		return "NodeName=worker-3 State=" + state + " Reason=stale\nNodeName=worker-8 State=IDLE\nNodeName=other-0 State=DOWN", nil
	})
	steps := WorkerRollingUpdate{runtime: runtime, slurm: framework.NewSlurmClient(runtime),
		workers:     []framework.WorkerInfo{{Name: "worker-3"}, {Name: "worker-8"}},
		nodeSet:     kubeobjects.NodeSet{Metadata: kubeobjects.ObjectMeta{Name: "worker"}},
		initialPods: map[string]workerPodSnapshot{"worker-3": {UID: "old-3"}, "worker-8": {UID: "old-8"}},
	}
	require.NoError(t, steps.waitForWorkersIdle(t.Context()))
	assert.Equal(t, 2, reads)
}

func TestIdleProblems(t *testing.T) {
	assert.Empty(t, idleProblems([]framework.SlurmNodeInfo{
		{Name: "worker-0", State: "IDLE"},
		{Name: "worker-1", State: "IDLE+CLOUD", Reason: "stale"},
	}))

	problems := idleProblems([]framework.SlurmNodeInfo{
		{Name: "worker-0", State: "IDLE+DRAIN", Reason: "soperator rolling update"},
		{Name: "worker-1", State: "MIXED"},
		{Name: "worker-2", State: "IDLE", Reason: "stale"},
		{Name: "worker-3", State: "IDLE"},
	})
	require.Len(t, problems, 2)
	assert.Contains(t, problems[0], "worker-0 state=IDLE+DRAIN")
	assert.Contains(t, problems[1], "worker-1 state=MIXED")
}

func TestWorkerRolloutBudget(t *testing.T) {
	for _, tc := range []struct {
		name           string
		value          *intstr.IntOrString
		replicas, want int
		wantErr        bool
	}{
		{"default", nil, 4, 1, false},
		{"integer", new(intstr.FromInt(2)), 4, 2, false},
		{"percentage floors", new(intstr.FromString("50%")), 3, 1, false},
		{"percentage allows two", new(intstr.FromString("75%")), 3, 2, false},
		{"percentage rounds to zero", new(intstr.FromString("10%")), 3, 1, false},
		{"clamped to replicas", new(intstr.FromInt(6)), 3, 3, false},
		{"zero budget follows controller minimum", new(intstr.FromInt(0)), 3, 1, false},
		{"invalid", new(intstr.FromString("bad")), 3, 0, true},
		{"empty NodeSet", nil, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := workerRolloutBudget(tc.value, tc.replicas)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestWorkerRolloutUnhealthyConfigurationIsNotOptional(t *testing.T) {
	nodeSet := kubeobjects.NodeSet{
		Spec:   kubeobjects.NodeSetSpec{Replicas: 2, GPU: kubeobjects.NodeSetGPUSpec{Enabled: true}, UpdateStrategy: kubeobjects.NodeSetUpdateStrategySlurmAwareRollingUpdate},
		Status: kubeobjects.NodeSetStatus{Phase: "Provisioning", Replicas: 1},
	}
	assert.Empty(t, workerRolloutConfigurationProblem(nodeSet, "soperator"))
	assert.NotEmpty(t, workerRolloutCandidateProblem(nodeSet, "soperator", 2))
}

func (r *rolloutJobRuntime) Jail() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		if strings.Contains(command, " && sbatch ") {
			r.submission = command
			r.submissions = append(r.submissions, command)
			if r.submissionError != nil {
				return "", r.submissionError
			}
			return strconv.Itoa(122 + len(r.submissions)), nil
		}
		if strings.HasPrefix(command, "squeue ") {
			return "RUNNING", nil
		}
		return "", fmt.Errorf("unexpected Slurm command: %s", command)
	})
}

func (*rolloutJobRuntime) Logf(string, ...any) {}

func TestRolloutJobGateCoversPreparationAndDrainPaths(t *testing.T) {
	preparation := 2 * workerRolloutJobStartWait
	maintenance := 2*nodeReplacementDrainTimeout + workerRolloutDrainTimeout
	assert.Greater(t, workerRolloutJobGateWait(), preparation+maintenance)
	assert.Greater(t, workerRolloutJobGateWait(), preparation+workerMK8sTimeout)
}

func TestRolloutJobSubmissionLeavesTimeToCompleteAfterGate(t *testing.T) {
	for _, workerCount := range []int{1, 11, 32} {
		t.Run(fmt.Sprintf("%d workers", workerCount), func(t *testing.T) {
			runtime := &rolloutJobRuntime{}
			workers := make([]framework.WorkerInfo, workerCount)
			workers[0].Name = "worker-0"
			steps := WorkerRollingUpdate{
				runtime: runtime, slurm: framework.NewSlurmClient(runtime), workers: workers,
				nodeSet: kubeobjects.NodeSet{Spec: kubeobjects.NodeSetSpec{GPU: kubeobjects.NodeSetGPUSpec{Enabled: true}}},
			}

			gateWait := workerRolloutJobGateWait()
			owned, err := steps.submitRolloutJob(t.Context(), workers[0], gateWait)
			require.NoError(t, err)
			assert.Contains(t, runtime.submission, "--time=1:10:00")
			assert.Greater(t, 70*time.Minute, gateWait)
			assert.Contains(t, runtime.submission, "--wrap="+framework.ShellQuote(framework.JobReleaseGate(owned.releasePath, gateWait)))
			assert.Contains(t, runtime.submission, "--no-requeue")
			assert.Contains(t, runtime.submission, "--gpus-per-node=1")
		})
	}
}

func TestWorkerRolloutJobsHaveIndependentTargetsAndReleaseGates(t *testing.T) {
	runtime := &rolloutJobRuntime{}
	steps := WorkerRollingUpdate{runtime: runtime, slurm: framework.NewSlurmClient(runtime),
		nodeSet: kubeobjects.NodeSet{Spec: kubeobjects.NodeSetSpec{GPU: kubeobjects.NodeSetGPUSpec{Enabled: true}}}}
	gateWait := workerRolloutJobGateWait()
	first, err := steps.submitRolloutJob(t.Context(), framework.WorkerInfo{Name: "worker-3"}, gateWait)
	require.NoError(t, err)
	second, err := steps.submitRolloutJob(t.Context(), framework.WorkerInfo{Name: "worker-8"}, gateWait)
	require.NoError(t, err)
	require.Len(t, runtime.submissions, 2)
	assert.NotEqual(t, first.job.ID, second.job.ID)
	assert.NotEqual(t, first.job.JobName, second.job.JobName)
	assert.NotEqual(t, first.releasePath, second.releasePath)
	for i, target := range []struct {
		worker string
		owned  workerRolloutJob
	}{{"worker-3", first}, {"worker-8", second}} {
		assert.Contains(t, runtime.submissions[i], "--nodelist="+framework.ShellQuote(target.worker))
		assert.Contains(t, runtime.submissions[i], "--wrap="+framework.ShellQuote(framework.JobReleaseGate(target.owned.releasePath, gateWait)))
		assert.Contains(t, runtime.submissions[i], "--time=1:10:00")
	}
}

func TestWorkerRolloutJobRetainsCleanupOwnershipAfterLostSubmissionResponse(t *testing.T) {
	runtime := &rolloutJobRuntime{submissionError: errors.New("lost sbatch response")}
	steps := WorkerRollingUpdate{runtime: runtime, slurm: framework.NewSlurmClient(runtime)}
	owned, err := steps.submitRolloutJob(t.Context(), framework.WorkerInfo{Name: "worker-0"}, workerRolloutJobGateWait())
	require.ErrorContains(t, err, "lost sbatch response")
	assert.Empty(t, owned.job.ID)
	assert.NotEmpty(t, owned.job.JobName)
	assert.NotEmpty(t, owned.releasePath)
}

func TestRolloutWaitDoesNotRetrySafetyViolation(t *testing.T) {
	runtime := &rolloutPollRuntime{}
	steps := &WorkerRollingUpdate{runtime: runtime}
	calls := 0
	err := steps.waitForRollout(t.Context(), "test", time.Second, time.Millisecond, func(context.Context) (bool, error) {
		calls++
		if calls == 1 {
			return false, rolloutInvariant("worker moved while job was running")
		}
		return true, nil
	})
	require.ErrorContains(t, err, "worker moved")
	assert.Equal(t, 1, calls)
}

func TestRolloutWaitRetriesTransientObservation(t *testing.T) {
	runtime := &rolloutPollRuntime{}
	steps := &WorkerRollingUpdate{runtime: runtime}
	calls := 0
	err := steps.waitForRollout(t.Context(), "test", time.Second, time.Millisecond, func(context.Context) (bool, error) {
		calls++
		if calls == 1 {
			return false, fmt.Errorf("temporary API error")
		}
		return true, nil
	})
	require.NoError(t, err)
	assert.Equal(t, 2, calls)
}

func (*rolloutPollRuntime) WaitFor(ctx context.Context, _ string, _, _ time.Duration, condition func(context.Context) (bool, error)) error {
	var last error
	for range 3 {
		done, err := condition(ctx)
		var permanent *framework.PermanentError
		if errors.As(err, &permanent) {
			return err
		}
		last = err
		if done && err == nil {
			return nil
		}
	}
	return fmt.Errorf("poll exhausted: %w", last)
}

func rolloutWorkerTestNodeSet(ephemeral bool) kubeobjects.NodeSet {
	return kubeobjects.NodeSet{
		Metadata: kubeobjects.ObjectMeta{Name: "worker", Namespace: "soperator"},
		Spec: kubeobjects.NodeSetSpec{
			ClusterName: "soperator", Replicas: 10, EphemeralNodes: new(ephemeral),
			GPU: kubeobjects.NodeSetGPUSpec{Enabled: true}, UpdateStrategy: kubeobjects.NodeSetUpdateStrategySlurmAwareRollingUpdate,
			MaxUnavailable: new(intstr.FromInt(2)),
		},
		Status: kubeobjects.NodeSetStatus{Phase: kubeobjects.NodeSetPhaseReady, Replicas: 2},
	}
}

func TestRolloutWorkerNamesUseStaticReplicasOrSparseActiveOrdinals(t *testing.T) {
	static := rolloutWorkerTestNodeSet(false)
	static.Spec.Replicas = 3
	for _, enabled := range []*bool{nil, new(false)} {
		static.Spec.EphemeralNodes = enabled
		names, err := rolloutWorkerNames(static, []int32{2})
		require.NoError(t, err)
		assert.Equal(t, []string{"worker-0", "worker-1", "worker-2"}, names)
	}
	ephemeral := rolloutWorkerTestNodeSet(true)
	names, err := rolloutWorkerNames(ephemeral, []int32{8, 3})
	require.NoError(t, err)
	assert.Equal(t, []string{"worker-3", "worker-8"}, names)
	names, err = rolloutWorkerNames(ephemeral, nil)
	require.NoError(t, err)
	assert.Empty(t, names, "no active workers must not be replaced by configured capacity")
	for _, active := range [][]int32{{-1}, {10}, {3, 3}} {
		_, err := rolloutWorkerNames(ephemeral, active)
		require.ErrorContains(t, err, "duplicate or out-of-range ordinal")
	}
}

func TestRolloutRequiresExactActivePodMembership(t *testing.T) {
	names := []string{"worker-3", "worker-8"}
	pod := func(name string) corev1.Pod { return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}} }
	require.NoError(t, requireRolloutPodNames(names, []corev1.Pod{pod("worker-8"), pod("worker-3")}))
	for _, pods := range [][]corev1.Pod{
		{pod("worker-3")},
		{pod("worker-3"), pod("worker-4")},
		{pod("worker-3"), pod("worker-3")},
		{pod("worker-3"), pod("worker-8"), pod("worker-9")},
	} {
		require.ErrorContains(t, requireRolloutPodNames(names, pods), "match active worker pods")
	}
}

func TestSelectRolloutWorkersIgnoresInactiveSlurmNodes(t *testing.T) {
	pool := []framework.WorkerInfo{
		{Name: "worker-0", SlurmNode: framework.SlurmNodeInfo{State: "IDLE+CLOUD+POWERED_DOWN"}},
		{Name: "worker-3", SlurmNode: framework.SlurmNodeInfo{State: "IDLE+CLOUD"}},
		{Name: "worker-8", SlurmNode: framework.SlurmNodeInfo{State: "IDLE+CLOUD"}},
	}
	workers, err := selectRolloutWorkers([]string{"worker-3", "worker-8"}, pool)
	require.NoError(t, err)
	assert.Equal(t, pool[1:], workers)
	_, err = selectRolloutWorkers([]string{"worker-3", "worker-9"}, pool)
	require.ErrorContains(t, err, "find active worker worker-9")
	_, err = selectRolloutWorkers([]string{"worker-3"}, append(pool, pool[1]))
	require.ErrorContains(t, err, "find unique Slurm worker worker-3")
}

func TestSparseRolloutReadinessUsesActiveWorkers(t *testing.T) {
	nodeSet := rolloutWorkerTestNodeSet(true)
	assert.Empty(t, workerRolloutCandidateProblem(nodeSet, "soperator", 2))
	nodeSet.Status.Replicas = 1
	assert.Equal(t, "phase=Ready ready=1/2", workerRolloutCandidateProblem(nodeSet, "soperator", 2))
}

func TestRolloutIdleUsesSharedSchedulabilitySemantics(t *testing.T) {
	for _, state := range []string{"IDLE", "IDLE+CLOUD", "IDLE+CLOUD+POWERED_DOWN", "IDLE+POWERING_UP", "IDLE+REBOOT_REQUESTED"} {
		assert.Empty(t, idleProblems([]framework.SlurmNodeInfo{{Name: "worker-3", State: state, Reason: "stale but schedulable"}}))
	}
	for _, flag := range []string{"DRAIN", "DOWN", "FAIL", "NOT_RESPONDING", "INVALID_REG"} {
		assert.NotEmpty(t, idleProblems([]framework.SlurmNodeInfo{{Name: "worker-3", State: "IDLE+CLOUD+" + flag}}), flag)
	}
}

func (r *rolloutWorkersRuntime) Kubectl() framework.ArgsScope {
	return framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
		r.calls = append(r.calls, "kubectl "+strings.Join(args, " "))
		if output, ok := r.kubeResponses[strings.Join(args, " ")]; ok {
			return output, nil
		}
		var object any
		switch args[1] {
		case "nodesets":
			nodeSets := r.nodeSets
			if len(nodeSets) == 0 {
				nodeSets = []kubeobjects.NodeSet{r.nodeSet}
			}
			object = kubeobjects.NodeSetList{Items: nodeSets}
		case "nodeset":
			object = r.nodeSet
			for _, ns := range r.nodeSets {
				if ns.Metadata.Name == args[2] {
					object = ns
				}
			}
		case "nodesetpowerstate":
			object = kubeobjects.NodeSetPowerState{Spec: kubeobjects.NodeSetPowerStateSpec{ActiveNodes: r.active}}
		case "pods":
			pods := r.pods
			if r.podsByNodeSet != nil {
				pods = nil
				for _, arg := range args {
					if name, ok := strings.CutPrefix(arg, "slurm.nebius.ai/nodeset="); ok {
						pods = r.podsByNodeSet[name]
						break
					}
				}
				if pods == nil {
					for _, nodeSet := range r.nodeSets {
						pods = append(pods, r.podsByNodeSet[nodeSet.Metadata.Name]...)
					}
				}
			}
			for _, arg := range args {
				if host, ok := strings.CutPrefix(arg, "spec.nodeName="); ok {
					var matching []corev1.Pod
					for _, pod := range pods {
						if pod.Spec.NodeName == host {
							matching = append(matching, pod)
						}
					}
					pods = matching
				}
			}
			object = corev1.PodList{Items: pods}
		case "pod":
			for _, pod := range r.pods {
				if pod.Name == args[2] {
					object = pod
				}
			}
			for _, pods := range r.podsByNodeSet {
				for _, pod := range pods {
					if pod.Name == args[2] {
						object = pod
					}
				}
			}
			if object == nil {
				return "", fmt.Errorf("unexpected pod: %v", args)
			}
		case "nodes":
			object = corev1.NodeList{Items: r.nodes}
		case "node":
			for _, node := range r.nodes {
				if node.Name == args[2] {
					object = node
				}
			}
			if object == nil {
				return "", fmt.Errorf("unexpected node: %v", args)
			}
		default:
			return "", fmt.Errorf("unexpected kubectl command: %v", args)
		}
		data, err := json.Marshal(object)
		if r.afterKubeRead != nil {
			r.afterKubeRead(args...)
		}
		return string(data), err
	})
}

func (r *rolloutWorkersRuntime) Controller() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.calls = append(r.calls, command)
		switch {
		case strings.HasPrefix(command, "scontrol create reservation"):
			for field := range strings.FieldsSeq(command) {
				if value, ok := strings.CutPrefix(field, "ReservationName="); ok {
					r.lease = strings.Trim(value, "'")
				}
				if value, ok := strings.CutPrefix(field, "Nodes="); ok {
					r.reservedNodes = strings.Trim(value, "'")
				}
			}
			return "", nil
		case strings.HasPrefix(command, "scontrol -o show reservation"):
			if r.lease == "" {
				if command == "scontrol -o show reservations" {
					return "No reservations in the system", nil
				}
				return "", errors.New("Invalid reservation name")
			}
			return fmt.Sprintf("ReservationName=%s Nodes=%s Flags=SPEC_NODES,STATIC Users=root Duration=08:00:00 State=ACTIVE", r.lease, r.reservedNodes), nil
		case strings.HasPrefix(command, "scontrol delete "):
			r.lease = ""
			return "", nil
		case strings.HasPrefix(command, "scancel "), strings.HasPrefix(command, "squeue "):
			return "", nil
		case strings.HasPrefix(command, "scontrol show hostnames "):
			return strings.ReplaceAll(strings.Trim(strings.TrimPrefix(command, "scontrol show hostnames "), "'"), ",", "\n"), nil
		case command == "scontrol -o show nodes", strings.HasPrefix(command, "scontrol -o show node "):
			nodeSets := r.nodeSets
			if len(nodeSets) == 0 {
				nodeSets = []kubeobjects.NodeSet{r.nodeSet}
			}
			var records []string
			for _, nodeSet := range nodeSets {
				for ordinal := range nodeSet.Spec.Replicas {
					name := fmt.Sprintf("%s-%d", nodeSet.Metadata.Name, ordinal)
					state := "IDLE"
					if len(r.nodeSets) == 0 {
						state = "IDLE+CLOUD+POWERED_DOWN"
						if ordinal == 0 || ordinal == 3 {
							state = "IDLE+CLOUD"
						}
					}
					if value := r.states[name]; value != "" {
						state = value
					}
					record := "NodeName=" + name + " State=" + state + " InstanceId=" + r.instanceID(name)
					if value := r.suspendTimes[name]; value != "" {
						record += " SuspendTime=" + value
					}
					records = append(records, record)
				}
			}
			return strings.Join(records, "\n"), nil
		case strings.HasPrefix(command, "sinfo "):
			var names []string
			if len(r.nodeSets) > 0 {
				for _, nodeSet := range r.nodeSets {
					for ordinal := range nodeSet.Spec.Replicas {
						names = append(names, fmt.Sprintf("%s-%d", nodeSet.Metadata.Name, ordinal))
					}
				}
			} else {
				for ordinal := range r.nodeSet.Spec.Replicas {
					names = append(names, fmt.Sprintf("worker-%d", ordinal))
				}
			}
			return strings.Join(names, "\n"), nil
		case strings.HasPrefix(command, "scontrol show node "):
			if len(r.nodeSets) > 0 {
				name := strings.Trim(strings.TrimPrefix(command, "scontrol show node "), "'")
				return "State=IDLE InstanceId=" + r.instanceID(name), nil
			}
			state := "IDLE+CLOUD+POWERED_DOWN"
			if command == "scontrol show node 'worker-0'" || command == "scontrol show node 'worker-3'" {
				state = "IDLE+CLOUD"
			}
			return "State=" + state, nil
		default:
			return "", fmt.Errorf("unexpected Slurm command: %s", command)
		}
	})
}

func (r *rolloutWorkersRuntime) Jail() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.calls = append(r.calls, command)
		switch {
		case strings.Contains(command, "sbatch "):
			r.submissions = append(r.submissions, command)
			return strconv.Itoa(100 + len(r.submissions)), nil
		case strings.HasPrefix(command, "mkdir -p "):
			return "", nil
		case strings.HasPrefix(command, "squeue "):
			return "RUNNING", nil
		case strings.HasPrefix(command, "timeout 180 srun "):
			return "", nil
		default:
			return "", fmt.Errorf("unexpected jail command: %s", command)
		}
	})
}

func (r *rolloutWorkersRuntime) Local() framework.ArgsScope {
	return framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
		r.calls = append(r.calls, strings.Join(args, " "))
		if r.local == nil {
			return "", fmt.Errorf("unexpected local command: %v", args)
		}
		return r.local(args...)
	})
}

func (r *rolloutWorkersRuntime) instanceID(name string) string {
	if id, ok := r.instanceIDs[name]; ok {
		return id
	}
	return name + "-instance"
}

func (r *rolloutWorkersRuntime) WaitFor(ctx context.Context, description string, _, _ time.Duration, condition func(context.Context) (bool, error)) error {
	done, err := condition(ctx)
	if err != nil {
		return err
	}
	if !done {
		return fmt.Errorf("%s remains pending", description)
	}
	return nil
}

func (*rolloutWorkersRuntime) Logf(string, ...any) {}

func TestSelectNodeSetSupportsSparseEphemeralWorkers(t *testing.T) {
	runtime := &rolloutWorkersRuntime{
		nodeSet:      rolloutWorkerTestNodeSet(true),
		active:       []int32{0, 3},
		suspendTimes: map[string]string{"worker-0": "INFINITE", "worker-3": "INFINITE"},
	}
	for _, ordinal := range runtime.active {
		name := fmt.Sprintf("worker-%d", ordinal)
		pod := readyWorkerPod(name, types.UID(name+"-uid"), nil)
		pod.ResourceVersion = "1"
		pod.Spec.NodeName = fmt.Sprintf("host-%d", ordinal)
		pod.Status.StartTime = new(metav1.Now())
		runtime.pods = append(runtime.pods, pod)
	}
	kubectl := framework.NewKubectlClient(runtime)
	slurm := framework.NewSlurmClient(runtime)
	steps := NewWorkerRollingUpdate(&framework.ClusterInfo{SlurmClusterName: "soperator"}, runtime, slurm, kubectl,
		framework.NewWorkerSelector(kubectl, slurm, "soperator"))
	require.NoError(t, steps.selectNodeSet(t.Context()))
	assert.Equal(t, []string{"worker-0", "worker-3"}, steps.workerNames)
	require.Len(t, steps.workers, 2)
	assert.Equal(t, "worker-3", steps.workers[1].Name)
	assert.Len(t, steps.initialPods, 2)
	assert.NotContains(t, strings.Join(runtime.calls, "\n"), "scontrol update")

	runtime.suspendTimes["worker-3"] = "300"
	err := steps.checkRolloutWorkerSet(t.Context())
	var invariant rolloutInvariantError
	require.ErrorAs(t, err, &invariant)
	assert.Contains(t, err.Error(), "worker-3 SuspendTime=\"300\"")

	runtime.suspendTimes["worker-3"] = "INFINITE"
	runtime.active = []int32{0, 4}
	called := false
	err = steps.waitForRollout(t.Context(), "detect external power change", time.Minute, time.Second, func(context.Context) (bool, error) {
		called = true
		return true, nil
	})
	require.ErrorAs(t, err, &invariant)
	assert.Contains(t, err.Error(), "active workers changed during rollout")
	assert.False(t, called, "active membership drift must fail before a successful condition can mask it")
}

func TestSelectNodeSetWithNoActiveWorkersSkips(t *testing.T) {
	runtime := &rolloutWorkersRuntime{nodeSet: rolloutWorkerTestNodeSet(true)}
	runtime.nodeSet.Status.Replicas = 0
	steps := &WorkerRollingUpdate{info: &framework.ClusterInfo{SlurmClusterName: "soperator"}, runtime: runtime, kubectl: framework.NewKubectlClient(runtime)}
	require.ErrorIs(t, steps.selectNodeSet(t.Context()), godog.ErrSkip)
	assert.NotContains(t, strings.Join(runtime.calls, "\n"), "scontrol")
}

func rolloutSelectionTestNodeSet(name string, replicas int32) kubeobjects.NodeSet {
	nodeSet := rolloutWorkerTestNodeSet(false)
	nodeSet.Metadata.Name = name
	nodeSet.Spec.Replicas = replicas
	nodeSet.Status.Replicas = replicas
	return nodeSet
}

func rolloutSelectionTestSteps(nodeSets ...kubeobjects.NodeSet) (*WorkerRollingUpdate, *rolloutWorkersRuntime) {
	runtime := &rolloutWorkersRuntime{nodeSets: nodeSets, podsByNodeSet: make(map[string][]corev1.Pod)}
	for _, nodeSet := range nodeSets {
		for ordinal := range nodeSet.Spec.Replicas {
			name := fmt.Sprintf("%s-%d", nodeSet.Metadata.Name, ordinal)
			pod := readyWorkerPod(name, types.UID(name+"-uid"), nil)
			pod.ResourceVersion = "1"
			pod.Namespace = framework.SoperatorNamespace
			pod.Spec.NodeName = name + "-host"
			pod.Spec.Hostname = name
			pod.Status.StartTime = new(metav1.Now())
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "slurmd", ContainerID: "containerd://" + name}}
			runtime.podsByNodeSet[nodeSet.Metadata.Name] = append(runtime.podsByNodeSet[nodeSet.Metadata.Name], pod)
			runtime.nodes = append(runtime.nodes, corev1.Node{ObjectMeta: metav1.ObjectMeta{
				Name: pod.Spec.NodeName, UID: types.UID(pod.Spec.NodeName + "-uid"),
			}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}})
		}
	}
	kubectl := framework.NewKubectlClient(runtime)
	slurm := framework.NewSlurmClient(runtime)
	steps := NewWorkerRollingUpdate(&framework.ClusterInfo{SlurmClusterName: "soperator"}, runtime, slurm, kubectl,
		framework.NewWorkerSelector(kubectl, slurm, "soperator"))
	return steps, runtime
}

func TestSelectNodeSetPrefersOnlyProtectedEphemeralCPUWorkers(t *testing.T) {
	for _, tt := range []struct {
		name      string
		cpuTime   string
		staticGPU bool
		want      string
	}{
		{name: "prefer protected CPU workers", cpuTime: "INFINITE", staticGPU: true, want: "cpu"},
		{name: "fall back to static GPU", cpuTime: "300", staticGPU: true, want: "gpu"},
		{name: "skip without an eligible NodeSet", cpuTime: "300"},
		{name: "skip without a reported SuspendTime"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cpu := rolloutSelectionTestNodeSet("cpu", 2)
			cpu.Spec.GPU.Enabled = false
			cpu.Spec.EphemeralNodes = new(true)
			nodeSets := []kubeobjects.NodeSet{cpu}
			if tt.staticGPU {
				nodeSets = append(nodeSets, rolloutSelectionTestNodeSet("gpu", 2))
			}
			steps, runtime := rolloutSelectionTestSteps(nodeSets...)
			runtime.active = []int32{0, 1}
			runtime.suspendTimes = map[string]string{"cpu-0": "INFINITE", "cpu-1": tt.cpuTime}

			err := steps.selectNodeSet(t.Context())
			if tt.want == "" {
				require.ErrorIs(t, err, godog.ErrSkip)
				assert.Empty(t, steps.nodeSet.Metadata.Name)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, steps.nodeSet.Metadata.Name)
			}
			assert.NotContains(t, strings.Join(runtime.calls, "\n"), "scontrol update")
		})
	}
}

func TestSelectNodeSetSearchesForTwoActiveWorkers(t *testing.T) {
	steps, runtime := rolloutSelectionTestSteps(rolloutSelectionTestNodeSet("a-gpu", 1), rolloutSelectionTestNodeSet("b-gpu", 2))
	require.NoError(t, steps.selectNodeSet(t.Context()))
	assert.Equal(t, "b-gpu", steps.nodeSet.Metadata.Name)
	assert.Equal(t, []string{"b-gpu-0", "b-gpu-1"}, steps.workerNames)
	assert.NotContains(t, strings.Join(runtime.calls, "\n"), "slurm.nebius.ai/nodeset=a-gpu", "unsuitable targets need no pod discovery")
}

func TestSelectNodeSetRequiresConcurrentRolloutBudgetBeforeStartingJobs(t *testing.T) {
	for _, tc := range []struct {
		name      string
		value     *intstr.IntOrString
		ephemeral bool
		wantSkip  bool
		wantError bool
	}{
		{name: "default permits only one", wantSkip: true},
		{name: "one unavailable", value: new(intstr.FromInt(1)), wantSkip: true},
		{name: "two unavailable", value: new(intstr.FromInt(2))},
		{name: "percentage allows both", value: new(intstr.FromString("100%"))},
		{name: "sparse active percentage permits only one", value: new(intstr.FromString("50%")), ephemeral: true, wantSkip: true},
		{name: "invalid budget fails", value: new(intstr.FromString("bad")), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodeSet := rolloutSelectionTestNodeSet("worker", 2)
			nodeSet.Spec.MaxUnavailable = tc.value
			steps, runtime := rolloutSelectionTestSteps(nodeSet)
			if tc.ephemeral {
				runtime.nodeSets = nil
				runtime.nodeSet = nodeSet
				runtime.nodeSet.Spec.Replicas = 10
				runtime.nodeSet.Spec.EphemeralNodes = new(true)
				runtime.active = []int32{0, 3}
			}
			err := steps.prepareRolloutWorkers(t.Context())
			if tc.wantSkip {
				require.ErrorIs(t, err, godog.ErrSkip)
			} else if tc.wantError {
				require.ErrorContains(t, err, "parse maxUnavailable")
				assert.NotErrorIs(t, err, godog.ErrSkip)
			} else {
				require.NoError(t, err)
				require.Len(t, runtime.submissions, 2)
				return
			}
			assert.Empty(t, runtime.submissions)
			assert.NotContains(t, strings.Join(runtime.calls, "\n"), "get pods", "reject the budget before pod discovery")
			assert.NotContains(t, strings.Join(runtime.calls, "\n"), "scontrol update")
		})
	}
}

func TestSelectNodeSetSearchesPastSingleWorkerBudget(t *testing.T) {
	limited := rolloutSelectionTestNodeSet("a-worker", 2)
	limited.Spec.MaxUnavailable = new(intstr.FromInt(1))
	steps, runtime := rolloutSelectionTestSteps(limited, rolloutSelectionTestNodeSet("b-worker", 2))
	require.NoError(t, steps.prepareRolloutWorkers(t.Context()))
	assert.Equal(t, "b-worker", steps.nodeSet.Metadata.Name)
	for _, submission := range runtime.submissions {
		assert.Contains(t, submission, "--nodelist='b-worker-")
	}
	assert.NotContains(t, strings.Join(runtime.calls, "\n"), "slurm.nebius.ai/nodeset=a-worker")
}

func TestSelectNodeSetSkipsOnlyUnsupportedCapacity(t *testing.T) {
	steps, runtime := rolloutSelectionTestSteps(rolloutSelectionTestNodeSet("a-gpu", 1), rolloutSelectionTestNodeSet("b-gpu", 1))
	require.ErrorIs(t, steps.selectNodeSet(t.Context()), godog.ErrSkip)
	assert.Empty(t, steps.nodeSet.Metadata.Name)
	assert.NotContains(t, strings.Join(runtime.calls, "\n"), "scontrol")

	runtime.nodeSets[0].Status.Phase = "Provisioning"
	err := steps.selectNodeSet(t.Context())
	require.ErrorContains(t, err, "require configured rollout NodeSet a-gpu to be healthy")
	assert.NotErrorIs(t, err, godog.ErrSkip, "configured but unhealthy resources must not be hidden by a skip")
}

func TestPrepareRolloutWorkersStartsTwoJobsWithoutMaintenanceSnapshots(t *testing.T) {
	steps, runtime := rolloutSelectionTestSteps(rolloutSelectionTestNodeSet("worker", 3))
	require.NoError(t, steps.prepareRolloutWorkers(t.Context()))
	require.Len(t, steps.targets, 2)
	require.Len(t, runtime.submissions, 2)
	assert.Len(t, steps.initialPods, 3, "the whole NodeSet remains part of final validation")
	for i, target := range steps.targets {
		worker := fmt.Sprintf("worker-%d", i)
		assert.Equal(t, worker, target.worker.Name)
		assert.Nil(t, target.replacement, "record provider identities only for a maintenance event")
		assert.Contains(t, runtime.submissions[i], "--nodelist="+framework.ShellQuote(worker))
	}
	assert.NotEqual(t, steps.targets[0].job.job.ID, steps.targets[1].job.job.ID)
	assert.NotEqual(t, steps.targets[0].job.releasePath, steps.targets[1].job.releasePath)
	calls := strings.Join(runtime.calls, "\n")
	assert.NotContains(t, calls, "containerrecreaterequest", "container recovery is observed from worker state")
}

func TestPrepareRolloutWorkersSupportsCPUJobsAndRequiresSlurmAwareStrategy(t *testing.T) {
	for _, strategy := range []string{kubeobjects.NodeSetUpdateStrategySlurmAwareRollingUpdate, "rollingUpdate"} {
		t.Run(strategy, func(t *testing.T) {
			nodeSet := rolloutSelectionTestNodeSet("worker", 2)
			nodeSet.Spec.GPU.Enabled = false
			nodeSet.Spec.UpdateStrategy = strategy
			steps, runtime := rolloutSelectionTestSteps(nodeSet)
			err := steps.prepareRolloutWorkers(t.Context())
			if strategy != kubeobjects.NodeSetUpdateStrategySlurmAwareRollingUpdate {
				require.ErrorIs(t, err, godog.ErrSkip)
				assert.Empty(t, runtime.submissions, "an unsupported strategy must not start rollout jobs")
				return
			}
			require.NoError(t, err)
			require.Len(t, runtime.submissions, 2)
			for _, command := range runtime.submissions {
				assert.NotContains(t, command, "--gpus-per-node")
			}
		})
	}
}

func TestRolloutIdleAndExplicitSmokeJobsUseWorkerKind(t *testing.T) {
	for _, gpu := range []bool{false, true} {
		t.Run(fmt.Sprintf("GPU enabled=%t", gpu), func(t *testing.T) {
			nodeSet := rolloutSelectionTestNodeSet("worker", 2)
			nodeSet.Spec.GPU.Enabled = gpu
			steps, runtime := rolloutSelectionTestSteps(nodeSet)
			require.NoError(t, steps.selectNodeSet(t.Context()))
			require.NoError(t, steps.waitForWorkersIdle(t.Context()))
			for _, command := range runtime.calls {
				assert.NotContains(t, command, "srun ", "the IDLE check must not hide the explicit smoke step")
			}
			smokeStart := len(runtime.calls)
			require.NoError(t, steps.runRolloutSmokeJobs(t.Context()))
			var smokeCommands []string
			for _, command := range runtime.calls {
				if strings.HasPrefix(command, "timeout 180 srun ") {
					smokeCommands = append(smokeCommands, command)
				}
			}
			expected := []string{"timeout 180 srun -w 'worker-0' hostname", "timeout 180 srun -w 'worker-1' hostname"}
			if gpu {
				expected = []string{
					"timeout 180 srun -w 'worker-0' --gpus-per-node=1 nvidia-smi -L >/dev/null",
					"timeout 180 srun -w 'worker-1' --gpus-per-node=1 nvidia-smi -L >/dev/null",
				}
			}
			assert.Equal(t, expected, smokeCommands, "each active worker should accept exactly one smoke job")
			assert.Equal(t, expected, runtime.calls[smokeStart:], "the smoke step only runs jobs")
		})
	}
}
