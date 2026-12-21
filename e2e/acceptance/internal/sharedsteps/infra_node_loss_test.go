package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

// infraNodeLossRuntime answers kubectl and jail commands from tables and evaluates every wait condition once.
type infraNodeLossRuntime struct {
	framework.Runtime
	t       *testing.T
	outputs map[string]string
	errs    map[string]error
	jail    map[string]string
	calls   []string
}

func (r *infraNodeLossRuntime) Kubectl() framework.ArgsScope {
	return framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
		key := strings.Join(args, " ")
		r.calls = append(r.calls, key)
		if err, ok := r.errs[key]; ok {
			return "", err
		}
		if output, ok := r.outputs[key]; ok {
			return output, nil
		}
		if args[0] == "exec" || args[0] == "delete" {
			return "", nil
		}
		// Unlisted namespaces of the health check, the component discovery and the worker hosts are empty.
		if strings.HasPrefix(key, "get pods -n ") && (strings.HasSuffix(key, " -l slurm.nebius.ai/worker!=true -o json") || isInfraTestPodQuery(key) ||
			strings.Contains(key, " -l slurm.nebius.ai/worker=true --field-selector spec.nodeName=")) ||
			strings.HasPrefix(key, "get deployments.apps,") {
			return `{"items":[]}`, nil
		}
		r.t.Errorf("unexpected kubectl %s", key)
		return `{"items":[]}`, nil
	})
}

func (r *infraNodeLossRuntime) Jail() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.calls = append(r.calls, "jail: "+command)
		output, ok := r.jail[command]
		if !ok {
			r.t.Errorf("unexpected jail command %s", command)
		}
		return output, nil
	})
}

func isInfraTestPodQuery(key string) bool {
	switch key {
	case infraTestControllerPods, infraTestAccountingPods, infraTestLoginPods, infraTestSoperatorPods, infraTestKruisePods,
		"get pods -n nfs-system -o json":
		return true
	}
	return false
}

func (r *infraNodeLossRuntime) Logf(format string, args ...any) {
	r.t.Logf(format, args...)
}

func (r *infraNodeLossRuntime) WaitFor(ctx context.Context, description string, _, _ time.Duration, condition func(context.Context) (bool, error)) error {
	done, err := condition(ctx)
	if err != nil {
		return fmt.Errorf("wait for %s: %w", description, err)
	}
	if !done {
		return fmt.Errorf("wait for %s: not done", description)
	}
	return nil
}

func newInfraNodeLossTest(t *testing.T) (*InfraNodeLoss, *infraNodeLossRuntime) {
	runtime := &infraNodeLossRuntime{t: t, outputs: map[string]string{}, errs: map[string]error{}, jail: map[string]string{}}
	info := &framework.ClusterInfo{SlurmClusterName: "soperator"}
	return NewInfraNodeLoss(info, runtime, nil, framework.NewKubectlClient(runtime), nil), runtime
}

func infraTestJSON(t *testing.T, value any) string {
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return string(data)
}

func infraTestPod(namespace, name, node string, ready bool) corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID(name + "-uid")},
		Spec:       corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: status},
		}},
	}
}

func infraTestNode(name, group string, ready bool) corev1.Node {
	node := readyWorkerMK8sHost(name, group)
	if group == "" {
		node.Labels = nil
	}
	if !ready {
		node.Status.Conditions[0].Status = corev1.ConditionFalse
	}
	return node
}

const (
	infraTestControllerPods = "get pods -n soperator -l app.kubernetes.io/instance=soperator,app.kubernetes.io/component=controller -o json"
	infraTestAccountingPods = "get pods -n soperator -l app.kubernetes.io/instance=soperator,app.kubernetes.io/component=accounting -o json"
	infraTestLoginPods      = "get pods -n soperator -l app.kubernetes.io/instance=soperator,app.kubernetes.io/component=login -o json"
	infraTestSoperatorPods  = "get pods -n soperator-system -l control-plane=controller-manager -o json"
	infraTestKruisePods     = "get pods -n kruise-system -l control-plane=controller-manager -o json"
)

func (r *infraNodeLossRuntime) setPods(t *testing.T, key string, pods ...corev1.Pod) {
	r.outputs[key] = infraTestJSON(t, corev1.PodList{Items: pods})
}

func (r *infraNodeLossRuntime) setNodes(t *testing.T, group string, nodes ...corev1.Node) {
	r.outputs["get nodes -l nebius.com/node-group-id="+group+" -o json"] = infraTestJSON(t, corev1.NodeList{Items: nodes})
	r.outputs["get nodes -l nebius.com/node-group-id in ("+group+") -o json"] = infraTestJSON(t, corev1.NodeList{Items: nodes})
	for _, node := range nodes {
		r.outputs["get node "+node.Name+" --ignore-not-found -o json"] = infraTestJSON(t, node)
	}
}

func TestDiscoverDeletionFindsTheControllerNodeAndItsGroup(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestControllerPods, infraTestPod("soperator", "controller-0", "ctrl-a", true))
	runtime.setPods(t, infraTestAccountingPods, infraTestPod("soperator", "accounting-x", "acct-a", true))
	runtime.setNodes(t, "group-ctrl", infraTestNode("ctrl-a", "group-ctrl", true))

	deletion, err := steps.discoverDeletion(t.Context(), infraController)

	require.NoError(t, err)
	assert.Equal(t, []string{"ctrl-a"}, deletion.nodes)
	assert.Equal(t, "group-ctrl", deletion.groupID)
	assert.Equal(t, 1, deletion.groupSize)
	assert.Equal(t, map[string]types.UID{"ctrl-a": "ctrl-a-uid"}, deletion.nodeUIDs)
	assert.Equal(t, []infraPodRef{{Namespace: "soperator", Name: "controller-0", UID: "controller-0-uid", Node: "ctrl-a"}}, deletion.pods)
}

func TestDiscoverDeletionSkipsNodesThatNoNodeGroupReplaces(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestControllerPods, infraTestPod("soperator", "controller-0", "ctrl-a", true))
	runtime.setNodes(t, "", infraTestNode("ctrl-a", "", true))

	_, err := steps.discoverDeletion(t.Context(), infraController)

	require.ErrorIs(t, err, godog.ErrSkip)
}

func TestDiscoverDeletionSkipsNodesSharedWithOtherComponents(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestControllerPods, infraTestPod("soperator", "controller-0", "shared", true))
	runtime.setPods(t, infraTestAccountingPods, infraTestPod("soperator", "accounting-x", "shared", true))

	_, err := steps.discoverDeletion(t.Context(), infraController)

	require.ErrorIs(t, err, godog.ErrSkip)
	assert.NotContains(t, strings.Join(runtime.calls, "\n"), "get node shared", "the skip happens before reading nodes")
}

func TestDiscoverDeletionFailsOnADegradedNodeGroup(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestAccountingPods, infraTestPod("soperator", "accounting-x", "acct-a", true))
	runtime.setNodes(t, "group-acct", infraTestNode("acct-a", "group-acct", true), infraTestNode("acct-b", "group-acct", false))

	_, err := steps.discoverDeletion(t.Context(), infraAccounting)

	require.ErrorContains(t, err, "check node group group-acct before the deletion: nodes acct-b are not Ready")
	require.NotErrorIs(t, err, godog.ErrSkip)
}

func TestDiscoverDeletionPicksSystemNodesOfTheManagers(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestSoperatorPods, infraTestPod("soperator-system", "soperator-controller-manager-1", "sys-c", true))
	runtime.setPods(t, infraTestKruisePods,
		infraTestPod("kruise-system", "kruise-controller-manager-1", "sys-c", true),
		infraTestPod("kruise-system", "kruise-controller-manager-2", "sys-a", true))
	runtime.setNodes(t, "group-sys",
		infraTestNode("sys-a", "group-sys", true), infraTestNode("sys-b", "group-sys", true), infraTestNode("sys-c", "group-sys", true))

	deletion, err := steps.discoverDeletion(t.Context(), infraSystem)

	require.NoError(t, err)
	assert.Equal(t, []string{"sys-c", "sys-a"}, deletion.nodes, "the Soperator manager node first, then a Kruise node")
	assert.Equal(t, 3, deletion.groupSize)
	assert.Len(t, deletion.pods, 3)
}

func TestDiscoverDeletionOfALoginNode(t *testing.T) {
	for _, test := range []struct {
		name     string
		pods     []corev1.Pod
		nodes    []string
		failover bool
	}{
		{
			name:  "single login",
			pods:  []corev1.Pod{infraTestPod("soperator", "login-0", "login-a", true)},
			nodes: []string{"login-a"},
		},
		{
			name:     "second login on another node",
			pods:     []corev1.Pod{infraTestPod("soperator", "login-1", "login-b", true), infraTestPod("soperator", "login-0", "login-a", true)},
			nodes:    []string{"login-a"},
			failover: true,
		},
		{
			name:  "second login on the same node",
			pods:  []corev1.Pod{infraTestPod("soperator", "login-0", "login-a", true), infraTestPod("soperator", "login-1", "login-a", true)},
			nodes: []string{"login-a"},
		},
		{
			name:  "second login is not Ready",
			pods:  []corev1.Pod{infraTestPod("soperator", "login-0", "login-a", true), infraTestPod("soperator", "login-1", "login-b", false)},
			nodes: []string{"login-a"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps, runtime := newInfraNodeLossTest(t)
			runtime.setPods(t, infraTestLoginPods, test.pods...)
			runtime.setNodes(t, "group-login", infraTestNode("login-a", "group-login", true), infraTestNode("login-b", "group-login", true))

			deletion, err := steps.discoverDeletion(t.Context(), infraLogin)

			require.NoError(t, err)
			assert.Equal(t, test.nodes, deletion.nodes)
			assert.Equal(t, test.failover, deletion.failover)
			for _, pod := range deletion.pods {
				assert.Equal(t, "login-a", pod.Node, "only the Pods of the deleted node must be replaced")
			}
		})
	}
}

func TestPickSystemNodes(t *testing.T) {
	group := []corev1.Node{infraTestNode("sys-c", "g", true), infraTestNode("sys-a", "g", true), infraTestNode("sys-b", "g", true)}
	manager := func(node string) corev1.Pod { return infraTestPod("soperator-system", "manager-"+node, node, true) }

	for _, test := range []struct {
		name     string
		managers []corev1.Pod
		group    []corev1.Node
		busy     map[string]string
		want     []string
		skip     string
	}{
		{name: "managers on two nodes", managers: []corev1.Pod{manager("sys-b"), manager("sys-c")}, group: group, want: []string{"sys-b", "sys-c"}},
		{name: "managers on one node are filled up in name order", managers: []corev1.Pod{manager("sys-b"), manager("sys-b")}, group: group, want: []string{"sys-b", "sys-a"}},
		{name: "managers outside the group are ignored", managers: []corev1.Pod{manager("sys-b"), manager("other")}, group: group, want: []string{"sys-b", "sys-a"}},
		{name: "fill-up avoids nodes of other components", managers: []corev1.Pod{manager("sys-b")}, group: group, busy: map[string]string{"sys-a": "login Pod"}, want: []string{"sys-b", "sys-c"}},
		{name: "a manager node with another component", managers: []corev1.Pod{manager("sys-b")}, group: group, busy: map[string]string{"sys-b": "controller Pod soperator/controller-0"}, skip: "system node sys-b also runs controller Pod soperator/controller-0"},
		{name: "a group that would lose every node", managers: []corev1.Pod{manager("sys-b")}, group: group[:2], skip: "the system node group has 2 nodes, deleting 2 would leave none"},
		{name: "not enough free nodes", managers: []corev1.Pod{manager("sys-b")}, group: group, busy: map[string]string{"sys-a": "x", "sys-c": "y"}, skip: "only 1 nodes"},
	} {
		t.Run(test.name, func(t *testing.T) {
			nodes, skip := pickSystemNodes(test.managers, test.group, test.busy, 2)
			if test.skip != "" {
				assert.Contains(t, skip, test.skip)
				assert.Empty(t, nodes)
				return
			}
			assert.Empty(t, skip)
			assert.Equal(t, test.want, nodes)
		})
	}
}

func TestInfraPodProblem(t *testing.T) {
	healthy := infraTestPod("soperator", "controller-0", "ctrl-b", true)
	assert.Empty(t, infraPodProblem(healthy, []string{"ctrl-a"}))

	stale := infraTestPod("soperator", "controller-0", "ctrl-a", true)
	assert.Equal(t, "Pod soperator/controller-0 is still bound to deleted node ctrl-a", infraPodProblem(stale, []string{"ctrl-a"}),
		"a Pod of a deleted node keeps its last Ready status")

	finished := infraTestPod("soperator", "job", "ctrl-a", false)
	finished.Status.Phase = corev1.PodFailed
	assert.Empty(t, infraPodProblem(finished, []string{"ctrl-a"}), "PodGC fails orphaned Pods before it deletes them")

	terminating := infraTestPod("soperator", "controller-0", "ctrl-b", true)
	terminating.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	assert.Equal(t, "Pod soperator/controller-0 is terminating", infraPodProblem(terminating, nil))

	pending := infraTestPod("soperator", "controller-0", "", false)
	pending.Status.Phase = corev1.PodPending
	assert.Equal(t, `Pod soperator/controller-0 is Pending and not Ready on node ""`, infraPodProblem(pending, nil))

	notReady := infraTestPod("soperator", "controller-0", "ctrl-b", false)
	assert.Equal(t, `Pod soperator/controller-0 is Running and not Ready on node "ctrl-b"`, infraPodProblem(notReady, nil))
}

func TestInfraWorkloadProblem(t *testing.T) {
	workload := func(kind string, replicas *int32) infraWorkload {
		var w infraWorkload
		w.Kind, w.Metadata.Namespace, w.Metadata.Name, w.Spec.Replicas = kind, "ns", "name", replicas
		return w
	}
	two := int32(2)

	deployment := workload("Deployment", &two)
	deployment.Status.AvailableReplicas = 1
	assert.Equal(t, "Deployment ns/name has 1 of 2 replicas available", infraWorkloadProblem(deployment))
	deployment.Status.AvailableReplicas = 2
	assert.Empty(t, infraWorkloadProblem(deployment))

	statefulSet := workload("StatefulSet", nil)
	assert.Equal(t, "StatefulSet ns/name has 0 of 1 replicas Ready", infraWorkloadProblem(statefulSet), "replicas default to one")
	statefulSet.Status.ReadyReplicas = 1
	assert.Empty(t, infraWorkloadProblem(statefulSet))

	assert.Empty(t, infraWorkloadProblem(workload("DaemonSet", nil)), "DaemonSets also count worker hosts, their Pods are checked instead")
}

func TestInfraHealthChecksWorkloadsAndPodsOfInfrastructureHosts(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.outputs["get deployments.apps,statefulsets.apps,statefulsets.apps.kruise.io -n soperator -l slurm.nebius.ai/worker!=true -o json"] = `{"items":[
		{"kind":"StatefulSet","apiVersion":"apps.kruise.io/v1beta1","metadata":{"namespace":"soperator","name":"login"},"spec":{"replicas":2},"status":{"readyReplicas":1}},
		{"kind":"Deployment","metadata":{"namespace":"soperator","name":"accounting"},"spec":{"replicas":1},"status":{"availableReplicas":1}}
	]}`
	// The controller runs in node group g, so every node of g is an infrastructure host.
	runtime.setPods(t, infraTestControllerPods, infraTestPod("soperator", "controller-0", "ctrl-a", true))
	runtime.setNodes(t, "g", infraTestNode("ctrl-a", "g", true), infraTestNode("ctrl-b", "g", true))
	jobPod := infraTestPod("soperator", "active-check", "", false)
	jobPod.Status.Phase = corev1.PodPending
	jobPod.OwnerReferences = []metav1.OwnerReference{{Kind: "Job", Name: "active-check"}}
	unscheduled := infraTestPod("soperator", "rest-0", "", false)
	unscheduled.Status.Phase = corev1.PodPending
	runtime.setPods(t, "get pods -n soperator -l slurm.nebius.ai/worker!=true -o json",
		infraTestPod("soperator", "controller-0", "ctrl-a", true),
		infraTestPod("soperator", "jail-mount-gpu", "gpu-1", false),
		infraTestPod("soperator", "jail-mount-ctrl", "ctrl-b", false),
		jobPod, unscheduled)
	runtime.setPods(t, "get pods -n nfs-system -l slurm.nebius.ai/worker!=true -o json", infraTestPod("nfs-system", "nfs-server-0", "nfs-a", true))

	problems, err := steps.infraHealthProblems(t.Context(), []string{"nfs-a"})

	require.NoError(t, err)
	assert.Equal(t, []string{
		`Pod soperator/jail-mount-ctrl is Running and not Ready on node "ctrl-b"`,
		`Pod soperator/rest-0 is Pending and not Ready on node ""`,
		"StatefulSet soperator/login has 1 of 2 replicas Ready",
		"Pod nfs-system/nfs-server-0 is still bound to deleted node nfs-a",
	}, problems, "Pods on worker hosts and Job Pods are left out")
}

func TestReplacementNodeCountAndGoneNodes(t *testing.T) {
	deleting := infraTestNode("new-c", "g", true)
	deleting.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	reregistered := infraTestNode("old-b", "g", true)
	reregistered.UID = "old-b-new-uid"
	deleted := map[string]types.UID{"old-a": "old-a-uid", "old-b": "old-b-uid", "old-c": "old-c-uid"}
	nodes := []corev1.Node{infraTestNode("old-a", "g", true), reregistered, infraTestNode("new-a", "g", true), infraTestNode("new-b", "g", false), deleting}

	assert.Equal(t, 2, replacementNodeCount(nodes, deleted), "new-a and old-b, which registered again under a new UID")
	assert.Equal(t, []string{"old-a", "old-c"}, goneNodeNames(nodes, deleted))
}

func TestOldPodsRemovedTellsAReplacementFromTheOldPod(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	steps.deletion = &infraNodeDeletion{pods: []infraPodRef{{Namespace: "soperator", Name: "controller-0", UID: "old-uid"}}}
	podKey := "get pod controller-0 -n soperator --ignore-not-found -o json"

	runtime.outputs[podKey] = infraTestJSON(t, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "controller-0", UID: "old-uid"}})
	removed, err := steps.oldPodsRemoved(t.Context())
	require.NoError(t, err)
	assert.False(t, removed)
	assert.True(t, steps.deletion.removedAt.IsZero())

	runtime.outputs[podKey] = infraTestJSON(t, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "controller-0", UID: "new-uid"}})
	removed, err = steps.oldPodsRemoved(t.Context())
	require.NoError(t, err)
	assert.True(t, removed, "the StatefulSet recreated the Pod under the same name")
	assert.False(t, steps.deletion.removedAt.IsZero())
}

func TestRecoveryProblemsRequireReplacementNodesAndPods(t *testing.T) {
	for _, test := range []struct {
		name     string
		podUID   types.UID
		newReady bool
		want     []string
	}{
		{name: "recovered", podUID: "new-uid", newReady: true},
		{name: "old Pod still exists", podUID: "old-uid", newReady: true, want: []string{"old Pods still exist"}},
		{name: "replacement node not Ready", podUID: "new-uid", want: []string{"node group g has 0 Ready replacement nodes, expected 1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps, runtime := newInfraNodeLossTest(t)
			steps.deletion = &infraNodeDeletion{
				component: infraController, nodes: []string{"old-a"}, groupID: "g", groupSize: 1,
				nodeUIDs: map[string]types.UID{"old-a": "old-a-uid"},
				pods:     []infraPodRef{{Namespace: "soperator", Name: "controller-0", UID: "old-uid", Node: "old-a"}},
			}
			runtime.outputs["get pod controller-0 -n soperator --ignore-not-found -o json"] = infraTestJSON(t,
				corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "controller-0", UID: test.podUID}})
			// A deleted node may still be listed for a moment; it never counts as a replacement.
			runtime.setNodes(t, "g", infraTestNode("old-a", "g", true), infraTestNode("new-a", "g", test.newReady))

			problems, err := steps.recoveryProblems(t.Context())

			require.NoError(t, err)
			assert.Equal(t, test.want, problems)
		})
	}
}

func TestNodesWereDeleted(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	steps.deletion = &infraNodeDeletion{nodes: []string{"ctrl-a"}, nodeUIDs: map[string]types.UID{"ctrl-a": "ctrl-a-uid"}}
	nodeKey := "get node ctrl-a --ignore-not-found -o json"

	runtime.outputs[nodeKey] = infraTestJSON(t, infraTestNode("ctrl-a", "g", true))
	deleted, err := steps.nodesWereDeleted(t.Context())
	require.NoError(t, err)
	assert.False(t, deleted, "the same node still exists")

	runtime.outputs[nodeKey] = ""
	deleted, err = steps.nodesWereDeleted(t.Context())
	require.NoError(t, err)
	assert.True(t, deleted)
}

func TestWaitForServiceCountsOnlySuccessesAfterTheOldPodsAreRemoved(t *testing.T) {
	removedAt := time.Now().Add(-time.Minute)
	for _, test := range []struct {
		name    string
		results []string
		limit   time.Duration
		wantErr string
	}{
		{name: "answers after the removal", results: []string{"ok", "down", "ok"}},
		{name: "answered only through the old Pod", results: []string{"ok", "ok", "down", "down"}, wantErr: "no answer since the old Pods were removed"},
		{name: "outage longer than the limit", results: []string{"down", "down", "down", "ok"}, limit: 15 * time.Second, wantErr: "longer than 15s"},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps, _ := newInfraNodeLossTest(t)
			steps.deletion = &infraNodeDeletion{at: removedAt.Add(-time.Minute), removedAt: removedAt}
			// Samples are 10 seconds apart and the third one starts 5 seconds after the removal.
			steps.probes["controller"] = &availabilityProbe{samples: availabilityTestSamples(removedAt.Add(-15*time.Second), test.results...)}

			err := steps.waitForService(t.Context(), "controller", "the Slurm controller", time.Hour, test.limit)

			if test.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.wantErr)
		})
	}
}

func TestLoginCheckRotatesOverReadyLoginPods(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestLoginPods,
		infraTestPod("soperator", "login-1", "b", true), infraTestPod("soperator", "login-0", "a", true), infraTestPod("soperator", "login-2", "c", false))
	check := steps.loginCheck()

	for range 3 {
		require.NoError(t, check(t.Context()))
	}

	var execs []string
	for _, call := range runtime.calls {
		if strings.HasPrefix(call, "exec ") {
			execs = append(execs, call)
		}
	}
	require.Len(t, execs, 3)
	command := `chroot /mnt/jail bash -lc timeout -s KILL 20 su - 'bob' -c 'test -w "$HOME"'`
	assert.Equal(t, "exec -n soperator login-0 -c sshd -- "+command, execs[0])
	assert.Equal(t, "exec -n soperator login-1 -c sshd -- "+command, execs[1])
	assert.Equal(t, "exec -n soperator login-0 -c sshd -- "+command, execs[2])
}

func TestLoginCheckFailsWithoutReadyLoginPods(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestLoginPods, infraTestPod("soperator", "login-0", "a", false))
	require.ErrorContains(t, steps.loginCheck()(t.Context()), "no Ready login Pod")
}

func TestDeleteNodesRecordsTheDeletionBeforeTheRequest(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestControllerPods, infraTestPod("soperator", "controller-0", "ctrl-a", true))
	runtime.setNodes(t, "g", infraTestNode("ctrl-a", "g", true))
	runtime.errs["delete node ctrl-a --wait=false"] = errors.New("connection reset")

	err := steps.deleteNodesOf(infraController)(t.Context())

	require.ErrorContains(t, err, "delete Kubernetes nodes ctrl-a: connection reset")
	assert.Contains(t, runtime.calls, "delete node ctrl-a --wait=false")
	require.NotNil(t, steps.deletion, "a lost response may still have deleted the node")
	assert.False(t, steps.deletion.at.IsZero())
	require.ErrorContains(t, steps.deleteNodesOf(infraController)(t.Context()), "the scenario already deleted nodes [ctrl-a]")
}

func TestDiscoverDeletionSkipsNodesWithWorkers(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestControllerPods, infraTestPod("soperator", "controller-0", "ctrl-a", true))
	runtime.setNodes(t, "group-ctrl", infraTestNode("ctrl-a", "group-ctrl", true))
	runtime.setPods(t, "get pods -n soperator -l slurm.nebius.ai/worker=true --field-selector spec.nodeName=ctrl-a -o json",
		infraTestPod("soperator", "worker-0", "ctrl-a", true))

	_, err := steps.discoverDeletion(t.Context(), infraController)

	require.ErrorIs(t, err, godog.ErrSkip)
	assert.NotContains(t, strings.Join(runtime.calls, "\n"), "get node ctrl-a", "the skip happens before reading nodes")
}

func TestDiscoverDeletionKeepsSystemNodesWithWorkers(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	runtime.setPods(t, infraTestSoperatorPods, infraTestPod("soperator-system", "soperator-controller-manager-1", "sys-a", true))
	runtime.setPods(t, "get pods -n soperator -l slurm.nebius.ai/worker=true --field-selector spec.nodeName=sys-b -o json",
		infraTestPod("soperator", "worker-0", "sys-b", true))
	runtime.setNodes(t, "group-sys",
		infraTestNode("sys-a", "group-sys", true), infraTestNode("sys-b", "group-sys", true), infraTestNode("sys-c", "group-sys", true))

	deletion, err := steps.discoverDeletion(t.Context(), infraSystem)

	require.NoError(t, err)
	assert.Equal(t, []string{"sys-a", "sys-c"}, deletion.nodes, "the node of worker-0 is not deleted")
}

func TestInfraPodsKeepOnlyTheNFSServerClaim(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	server := infraTestPod("nfs-system", "nfs-server-0", "nfs-a", true)
	server.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "nfs-server-storage"},
	}}}
	runtime.setPods(t, "get pods -n nfs-system -o json", infraTestPod("nfs-system", "csi-nfs-node-x", "nfs-a", true), server)

	pods, err := steps.infraPods(t.Context())

	require.NoError(t, err)
	require.Len(t, pods[infraNFS], 1)
	assert.Equal(t, "nfs-server-0", pods[infraNFS][0].Name)
}

func TestHomeIsServedByInClusterNFS(t *testing.T) {
	server := infraTestPod("nfs-system", "nfs-server-0", "nfs-a", true)
	server.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "nfs-server-storage"},
	}}}
	pending := server
	pending.Spec.NodeName = ""
	pending.Status = corev1.PodStatus{Phase: corev1.PodPending}

	for _, test := range []struct {
		name    string
		pods    []corev1.Pod
		fsType  string
		skip    bool
		wantErr string
	}{
		{name: "no NFS server", skip: true},
		{name: "server not scheduled", pods: []corev1.Pod{pending}, wantErr: "check NFS server Pod nfs-system/nfs-server-0: phase=Pending"},
		{name: "home on another file system", pods: []corev1.Pod{server}, fsType: "virtiofs", skip: true},
		{name: "home on NFS", pods: []corev1.Pod{server}, fsType: "nfs4"},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps, runtime := newInfraNodeLossTest(t)
			runtime.setPods(t, "get pods -n nfs-system -o json", test.pods...)
			runtime.jail["findmnt -n -o FSTYPE --target /home"] = test.fsType + "\n"

			err := steps.homeIsServedByInClusterNFS(t.Context())

			switch {
			case test.skip:
				require.ErrorIs(t, err, godog.ErrSkip)
			case test.wantErr != "":
				require.ErrorContains(t, err, test.wantErr)
				assert.NotContains(t, runtime.calls, "jail: findmnt -n -o FSTYPE --target /home", "reading /home of a dead NFS server hangs")
			default:
				require.NoError(t, err)
			}
		})
	}
}

func TestCleanupWaitsForTheNodeGroupOfDeletedNodes(t *testing.T) {
	for _, test := range []struct {
		name     string
		nodeErr  error
		newReady bool
		wantErr  string
	}{
		{name: "recovered", newReady: true},
		{name: "not recovered", wantErr: "recover controller node group g after deleting nodes ctrl-a"},
		{name: "node read fails", nodeErr: errors.New("connection refused"), newReady: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps, runtime := newInfraNodeLossTest(t)
			steps.deletion = &infraNodeDeletion{
				component: infraController, nodes: []string{"ctrl-a"}, nodeUIDs: map[string]types.UID{"ctrl-a": "ctrl-a-uid"},
				groupID: "g", groupSize: 1, at: time.Now().Add(-time.Minute),
				pods: []infraPodRef{{Namespace: "soperator", Name: "controller-0", UID: "old-uid", Node: "ctrl-a"}},
			}
			runtime.outputs["get node ctrl-a --ignore-not-found -o json"] = ""
			if test.nodeErr != nil {
				runtime.errs["get node ctrl-a --ignore-not-found -o json"] = test.nodeErr
			}
			runtime.outputs["get pod controller-0 -n soperator --ignore-not-found -o json"] = ""
			runtime.setNodes(t, "g", infraTestNode("ctrl-b", "g", test.newReady))
			ctx := framework.WithWorkerCleanup(t.Context())

			steps.CleanupAndReset(ctx)

			assert.Contains(t, runtime.calls, "get nodes -l nebius.com/node-group-id=g -o json", "cleanup checked the recovery")
			assert.Nil(t, steps.deletion)
			err := framework.FinishWorkerReservation(ctx, nil)
			if test.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.wantErr)
		})
	}
}

func TestCleanupSkipsRecoveryWhenTheNodesStillExist(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	steps.deletion = &infraNodeDeletion{
		component: infraController, nodes: []string{"ctrl-a"}, nodeUIDs: map[string]types.UID{"ctrl-a": "ctrl-a-uid"}, groupID: "g",
	}
	runtime.outputs["get node ctrl-a --ignore-not-found -o json"] = infraTestJSON(t, infraTestNode("ctrl-a", "g", true))
	ctx := framework.WithWorkerCleanup(t.Context())

	steps.CleanupAndReset(ctx)

	require.NoError(t, framework.FinishWorkerReservation(ctx, nil))
	assert.NotContains(t, runtime.calls, "get nodes -l nebius.com/node-group-id=g -o json")
}

func TestCleanupWithoutStateDoesNothing(t *testing.T) {
	steps, runtime := newInfraNodeLossTest(t)
	steps.CleanupAndReset(t.Context())
	assert.Empty(t, runtime.calls)
	assert.NotNil(t, steps.probes)
}

func TestTimelineReportsTheDeletionAndOutages(t *testing.T) {
	steps, _ := newInfraNodeLossTest(t)
	at := time.Date(2026, 12, 15, 12, 43, 27, 0, time.UTC)
	steps.deletion = &infraNodeDeletion{
		component: infraController, nodes: []string{"ctrl-a"}, groupID: "g", groupSize: 1, at: at,
		pods:      []infraPodRef{{Namespace: "soperator", Name: "controller-0", UID: "u", Node: "ctrl-a"}},
		removedAt: at.Add(72 * time.Second), recoveredAt: at.Add(9*time.Minute + 17*time.Second),
	}
	steps.probes["controller"] = &availabilityProbe{samples: availabilityTestSamples(at, "ok", "down", "ok")}

	assert.Equal(t, `component: controller
node group: g (1 Ready nodes before)
deleted nodes: ctrl-a
deleted at: 2026-12-15T12:43:27Z
old Pod: soperator/controller-0@ctrl-a uid=u
old Pods removed after: 1m12s
recovered after: 9m17s
probe controller: 3 attempts, 1 failed, 1 outages
  unavailable for 10s from 2026-12-15T12:43:37Z until 2026-12-15T12:43:47Z, 1 failed attempts, first error: down
`, steps.timeline(at.Add(time.Hour)))
}

func TestHomeProbeHasNoShellExpansion(t *testing.T) {
	assert.NotContains(t, infraNodeLossHomeProbe, "$", "sudo -iu expands $ in the login shell on the login node, before srun starts")
}

func TestControllerAndLoginUnavailableAtMost(t *testing.T) {
	base := time.Date(2026, 12, 16, 11, 32, 0, 0, time.UTC)
	steps, _ := newInfraNodeLossTest(t)
	steps.probes = map[string]*availabilityProbe{
		// The controller was down for 30 seconds, like during the cluster DNS gap after a system node loss.
		infraNodeLossControllerProbe: {samples: availabilityTestSamples(base, "ok", "down", "down", "down", "ok")},
		infraNodeLossLoginProbe:      {samples: availabilityTestSamples(base, "ok", "ok")},
	}

	require.NoError(t, steps.controllerAndLoginUnavailableAtMost(t.Context(), 1))
	require.ErrorContains(t, steps.controllerAndLoginUnavailableAtMost(t.Context(), 0), "check the controller outage: unavailable for 30s")

	delete(steps.probes, infraNodeLossLoginProbe)
	require.ErrorContains(t, steps.controllerAndLoginUnavailableAtMost(t.Context(), 1), "check login availability: it is not probed")
}
