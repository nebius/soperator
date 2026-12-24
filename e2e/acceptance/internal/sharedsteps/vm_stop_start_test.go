package sharedsteps

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func vmStopStartTestWorker(name, nodeSet, state string) framework.WorkerInfo {
	return framework.WorkerInfo{
		Name:        name,
		NodeSetName: nodeSet,
		SlurmNode:   framework.SlurmNodeInfo{Name: name, State: state, InstanceID: "instance-" + name},
	}
}

func vmStopStartTestSnapshot(nodeSets []framework.NodeSetInfo, workers ...framework.WorkerInfo) framework.WorkerSnapshot {
	snapshot := framework.WorkerSnapshot{NodeSets: nodeSets, WorkersByNodeSet: map[string][]framework.WorkerInfo{}}
	for _, worker := range workers {
		snapshot.Workers = append(snapshot.Workers, worker)
		snapshot.WorkersByNodeSet[worker.NodeSetName] = append(snapshot.WorkersByNodeSet[worker.NodeSetName], worker)
	}
	return snapshot
}

func TestSelectVMStopStartWorkersPlansConfiguredMembership(t *testing.T) {
	names, skipped, err := selectVMStopStartWorkers([]framework.NodeSetInfo{
		{Name: "cpu", Replicas: 3}, {Name: "gpu", Replicas: 1},
		{Name: "eph", Replicas: 2, Ephemeral: true}, {Name: "empty"},
	}, 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"cpu-0", "cpu-1", "gpu-0"}, names)
	assert.Equal(t, []string{"skipping ephemeral NodeSet eph"}, skipped)

	names, _, err = selectVMStopStartWorkers([]framework.NodeSetInfo{{Name: "eph", Replicas: 2, Ephemeral: true}}, 2)
	require.NoError(t, err)
	assert.Empty(t, names)
	for _, count := range []int{0, 3} {
		_, _, err := selectVMStopStartWorkers(nil, count)
		assert.ErrorContains(t, err, "invalid worker count")
	}
}

func TestVMStopStartCheckJobUsesFiniteTargetedAllocation(t *testing.T) {
	runtime := &vmStopStartStepRuntime{}
	steps := newVMStopStartTestSteps(runtime)
	_, err := steps.runCheckJob(t.Context(), []string{"worker-0", "worker-1"}, "nvidia-smi -L", "--gpus-per-node=8")
	require.NoError(t, err)
	command := runtime.commands[0]
	for _, arg := range []string{"--partition=main", "--immediate=120", "--ntasks-per-node=1", "--gpus-per-node=8", "--nodes=2", "--nodelist=worker-0,worker-1", "--time=0:05:00"} {
		assert.Contains(t, command, arg)
	}
}

func TestParseVMStopStartJobReports(t *testing.T) {
	output := "srun: job 7 queued and waiting for resources\nvm_stop_start_node=worker-1\nvm_stop_start_node=worker-0\n"
	assert.Equal(t, []string{"worker-1", "worker-0"}, parseValuesForKey(output, vmStopStartNodeKey))

	counts, err := parseVMStopStartGPUCounts("vm_stop_start_gpus=worker-0 8\nvm_stop_start_gpus=worker-1 0\nnoise\n")
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"worker-0": 8, "worker-1": 0}, counts)

	_, err = parseVMStopStartGPUCounts("vm_stop_start_gpus=worker-0\n")
	assert.ErrorContains(t, err, "parse GPU job report")
}

func TestTopologyPlacementProblems(t *testing.T) {
	expected := map[string][]string{
		"worker-0": {"tree-ib"},
		"worker-1": {"block-nvl", "tree-ib"},
		"worker-2": {"tree-ib"},
		"cpu-0":    nil,
	}
	placements := map[string]map[string]string{
		"worker-0": {"tree-ib": "sw-c"},
		"worker-1": {"tree-ib": "sw-a"},
		"worker-2": {"tree-ib": "unknown"},
	}

	assert.Equal(t, []string{
		"worker-1 is placed in topologies [tree-ib], expected [block-nvl tree-ib]",
		"worker-2 is under tree-ib/unknown",
	}, topologyPlacementProblems([]string{"worker-0", "worker-1", "worker-2", "cpu-0"}, expected, placements),
		"worker-0 moved to another switch, which is fine; cpu-0 is in no topology before or after")
}

type vmStopStartStepRuntime struct {
	computeInstanceRuntime
	jail       map[string]string
	jailErrors map[string]error
	// controller answers every controller command without a prefix match in controllerOutputs.
	controller        string
	controllerOutputs map[string]string
	// kubectl answers every kubectl command.
	kubectl  string
	commands []string
}

func (r *vmStopStartStepRuntime) Jail() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.commands = append(r.commands, "jail: "+command)
		for prefix, err := range r.jailErrors {
			if strings.HasPrefix(command, prefix) {
				return "", err
			}
		}
		for prefix, output := range r.jail {
			if strings.HasPrefix(command, prefix) {
				return output, nil
			}
		}
		return "", nil
	})
}

func (r *vmStopStartStepRuntime) Kubectl() framework.ArgsScope {
	return framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
		r.commands = append(r.commands, "kubectl: "+strings.Join(args, " "))
		if r.kubectl == "" {
			if args[1] == "pods" {
				return `{"items":[{"metadata":{"name":"worker-0"},"spec":{"hostname":"worker-0","nodeName":"host"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"worker-1"},"spec":{"hostname":"worker-1","nodeName":"host"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`, nil
			}
			return `{"metadata":{"name":"host","uid":"host-uid"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`, nil
		}
		return r.kubectl, nil
	})
}

func (r *vmStopStartStepRuntime) Controller() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.commands = append(r.commands, "controller: "+command)
		for prefix, output := range r.controllerOutputs {
			if strings.HasPrefix(command, prefix) {
				return vmStopStartRecoveredNodes(output), nil
			}
		}
		return vmStopStartRecoveredNodes(r.controller), nil
	})
}

func newVMStopStartTestSteps(runtime *vmStopStartStepRuntime) *VMStopStart {
	steps := NewVMStopStart(runtime, framework.NewSlurmClient(runtime), framework.NewKubectlClient(runtime), nil)
	steps.workers = []framework.WorkerInfo{
		vmStopStartTestWorker("worker-0", "worker", "IDLE+RESERVED"),
		vmStopStartTestWorker("worker-1", "worker", "IDLE+RESERVED"),
	}
	if runtime.controller == "" {
		runtime.controller = "NodeName=worker-0 State=IDLE+RESERVED SlurmdStartTime=2026-12-10T12:00:00\nNodeName=worker-1 State=IDLE+RESERVED SlurmdStartTime=2026-12-10T12:00:00\n"
	}
	return steps
}

func TestControllerAnswersQueriesWithoutRetries(t *testing.T) {
	runtime := &vmStopStartStepRuntime{jail: map[string]string{"sinfo": "worker-0|2|40|drained*\nworker-1|2|40|idle*\nworker-2|2|40|idle\n"}}
	require.NoError(t, newVMStopStartTestSteps(runtime).controllerAnswers(t.Context()))
	assert.Equal(t, []string{"jail: " + partitionNodesCommand("main"), "jail: squeue -h -o '%i' >/dev/null"}, runtime.commands)

	runtime = &vmStopStartStepRuntime{jail: map[string]string{"sinfo": "worker-0|2|40|idle*\n"}}
	assert.ErrorContains(t, newVMStopStartTestSteps(runtime).controllerAnswers(t.Context()), "sinfo does not list stopped workers worker-1")

	runtime = &vmStopStartStepRuntime{jailErrors: map[string]error{"sinfo": errors.New("Unable to contact slurm controller")}}
	err := newVMStopStartTestSteps(runtime).controllerAnswers(t.Context())
	assert.ErrorContains(t, err, "Unable to contact slurm controller")
	assert.Len(t, runtime.commands, 1, "a controller that answers only after a retry is not answering")
}

func TestJobRunsAcrossReservedWorkersRequiresEveryWorker(t *testing.T) {
	runtime := &vmStopStartStepRuntime{jail: map[string]string{"'env' 'srun'": "vm_stop_start_node=worker-1\nvm_stop_start_node=worker-0\n"}}
	require.NoError(t, newVMStopStartTestSteps(runtime).jobRunsAcrossReservedWorkers(t.Context()))
	require.Len(t, runtime.commands, 1)
	assert.Contains(t, runtime.commands[0], "'--nodes=2'")
	assert.Contains(t, runtime.commands[0], "'--nodelist=worker-0,worker-1'")

	runtime = &vmStopStartStepRuntime{jail: map[string]string{"'env' 'srun'": "vm_stop_start_node=worker-1\n"}}
	assert.ErrorContains(t, newVMStopStartTestSteps(runtime).jobRunsAcrossReservedWorkers(t.Context()),
		"did not run on worker-0")
}

func TestGPUJobChecksEveryGPUOfEveryReservedGPUWorker(t *testing.T) {
	runtime := &vmStopStartStepRuntime{jail: map[string]string{"'env' 'srun'": "vm_stop_start_gpus=worker-0 8\nvm_stop_start_gpus=worker-1 7\n"}}
	steps := newVMStopStartTestSteps(runtime)
	for i := range steps.workers {
		steps.workers[i].HasGPU = true
		steps.workers[i].SlurmNode.GPUCount = 8
	}
	err := steps.jobSeesEveryGPUOfReservedGPUWorkers(t.Context())
	assert.ErrorContains(t, err, "expected 8 GPUs per worker: worker-1 sees 7 GPUs")
	assert.Contains(t, runtime.commands[0], "'--gpus-per-node=8'")

	runtime = &vmStopStartStepRuntime{}
	require.NoError(t, newVMStopStartTestSteps(runtime).jobSeesEveryGPUOfReservedGPUWorkers(t.Context()))
	assert.Empty(t, runtime.commands, "CPU-only stop-starts have no GPU job to run")
}

func TestVMStopStartCleanupRestoresInstancesAndLeavesReleaseToFramework(t *testing.T) {
	runtime := &vmStopStartStepRuntime{
		computeInstanceRuntime: computeInstanceRuntime{states: map[string][]string{
			"instance-worker-0": {"STOPPED", "RUNNING"},
			"instance-worker-1": {"RUNNING"},
		}},
		controller: "NodeName=worker-0 State=IDLE+RESERVED\nNodeName=worker-1 State=IDLE+RESERVED\n",
	}
	steps := newVMStopStartTestSteps(runtime)
	steps.workersDisrupted = true

	steps.CleanupAndReset(t.Context())

	assert.Contains(t, runtime.calls, "nebius compute instance start --id instance-worker-0 --async --format json")
	assert.NotContains(t, runtime.calls, "nebius compute instance start --id instance-worker-1 --async --format json")
	assert.NotContains(t, strings.Join(runtime.commands, "\n"), "scontrol delete")
	assert.Empty(t, steps.workers)
	assert.False(t, steps.workersDisrupted)

	runtime.commands = nil
	steps.CleanupAndReset(t.Context())
	assert.Empty(t, runtime.commands, "cleanup without tracked state does nothing")
}

const vmStopStartTestTopoconf = "- topology: tree-ib\n  cluster_default: true\n  tree:\n    switches:\n" +
	"      - switch: root\n        children: sw-c,unknown\n" +
	"      - switch: sw-c\n        nodes: worker-0\n      - switch: unknown\n        nodes: worker-1\n" +
	"- topology: block-nvl\n  block:\n    blocks:\n      - block: block-0\n        nodes: worker-[0-1]\n" +
	"- topology: flat\n  flat: true\n"

func TestReadTopologyPlacementsReadsLeavesAndBlocksOfReservedWorkers(t *testing.T) {
	runtime := &vmStopStartStepRuntime{controllerOutputs: map[string]string{
		"scontrol show topoconf": vmStopStartTestTopoconf,
		"scontrol show topology 'tree-ib'": "SwitchName=root Level=1 LinkSpeed=0 Nodes=worker-[0-1],other-0 Switches=sw-c,unknown\n" +
			"SwitchName=sw-c Level=0 LinkSpeed=0 Nodes=worker-0,other-0\n" +
			"SwitchName=unknown Level=0 LinkSpeed=0 Nodes=worker-1\n",
		"scontrol show topology 'block-nvl'": "BlockName=block-0 BlockIndex=0 Nodes=worker-[0-1] BlockSize=18\n",
		"scontrol show hostnames":            "worker-0\nworker-1\n",
	}}
	steps := newVMStopStartTestSteps(runtime)

	placements, err := steps.readTopologyPlacements(t.Context(), newCachedHostlistExpander(runtime), runtime.Controller().Run)

	require.NoError(t, err)
	assert.Equal(t, map[string]map[string]string{
		"worker-0": {"tree-ib": "sw-c", "block-nvl": "block-0"},
		"worker-1": {"tree-ib": "unknown", "block-nvl": "block-0"},
	}, placements, "only level-0 switches place a node, workers that are not reserved are left out, and flat is skipped")
	assert.NotContains(t, runtime.commands, "controller: scontrol show topology 'flat'")
}

func TestReservedWorkersRejoinTopologiesAcceptsAMoveButNotUnknown(t *testing.T) {
	newSteps := func(tree string) *VMStopStart {
		runtime := &vmStopStartStepRuntime{controllerOutputs: map[string]string{
			"scontrol show topoconf":           "- topology: tree-ib\n  tree:\n    switches:\n      - switch: sw-a\n        nodes: worker-[0-1]\n",
			"scontrol show topology 'tree-ib'": tree,
		}}
		steps := newVMStopStartTestSteps(runtime)
		steps.topologies = map[string][]string{"worker-0": {"tree-ib"}, "worker-1": {"tree-ib"}}
		return steps
	}

	steps := newSteps("SwitchName=root Level=1 Nodes=worker-0,worker-1\nSwitchName=sw-c Level=0 Nodes=worker-0\nSwitchName=sw-d Level=0 Nodes=worker-1\n")
	require.NoError(t, steps.reservedWorkersRejoinTopologies(t.Context()),
		"both workers started on hosts under other switches, and slurmctld places them there")

	steps = newSteps("SwitchName=root Level=1 Nodes=worker-0,worker-1\nSwitchName=sw-c Level=0 Nodes=worker-0\nSwitchName=unknown Level=0 Nodes=worker-1\n")
	assert.ErrorContains(t, steps.reservedWorkersRejoinTopologies(t.Context()), "worker-1 is under tree-ib/unknown")

	steps = newSteps("SwitchName=root Level=1 Nodes=worker-0\nSwitchName=sw-c Level=0 Nodes=worker-0\n")
	assert.ErrorContains(t, steps.reservedWorkersRejoinTopologies(t.Context()), "worker-1 is placed in topologies [], expected [tree-ib]")
}

func TestDrainOneWorkerUsesAnUnownedReasonAndVerifiesTheDrain(t *testing.T) {
	drained := "State=IDLE+DRAIN+RESERVED Reason=" + vmStopStartDrainReason + " [root@2026-11-11T10:00:00]"
	runtime := &vmStopStartStepRuntime{controllerOutputs: map[string]string{
		"scontrol -o show node ": "NodeName=worker-0 " + drained + "\nNodeName=worker-1 " + drained + "\n",
	}}
	steps := newVMStopStartTestSteps(runtime)

	require.NoError(t, steps.drainOneWorker(t.Context()))

	assert.Contains(t, []string{"worker-0", "worker-1"}, steps.drainedWorker)
	assert.Contains(t, runtime.commands,
		"jail: 'scontrol' 'update' 'nodename="+steps.drainedWorker+"' 'state=DRAIN' 'reason=e2e vm stop-start manual drain'")
	assert.NotContains(t, vmStopStartDrainReason, "[", "a bracketed prefix could match a reason a Soperator controller or check owns and clears")

	runtime = &vmStopStartStepRuntime{controllerOutputs: map[string]string{
		"scontrol -o show node ": "NodeName=worker-0 State=IDLE+RESERVED\nNodeName=worker-1 State=IDLE+RESERVED\n",
	}}
	steps = newVMStopStartTestSteps(runtime)
	err := steps.drainOneWorker(t.Context())
	require.NotEmpty(t, steps.drainedWorker, "ownership is recorded before the request so cleanup still resumes it")
	assert.ErrorContains(t, err, "worker "+steps.drainedWorker+" is not drained after the drain request")
}

func TestReturnToServiceAcceptsTheDrainedWorkerOnlyWhenItRespondsAgain(t *testing.T) {
	runtime := &vmStopStartStepRuntime{controllerOutputs: map[string]string{
		"scontrol -o show node ": "NodeName=worker-0 State=IDLE+DRAIN+RESERVED Reason=manual\nNodeName=worker-1 State=IDLE+RESERVED\n",
	}}
	steps := newVMStopStartTestSteps(runtime)
	steps.drainedWorker = "worker-0"
	steps.workersDisrupted = true
	require.NoError(t, steps.reservedWorkersReturnToService(t.Context()))
	assert.True(t, steps.workersDisrupted, "cleanup retains VM recovery ownership until finalization")

	steps.drainedWorker = ""
	steps.workersDisrupted = true
	assert.ErrorContains(t, steps.reservedWorkersReturnToService(t.Context()), `worker-0 state=IDLE+DRAIN+RESERVED reason="manual"`,
		"a worker nobody drained must come back without a drain")
	assert.True(t, steps.workersDisrupted, "cleanup must still wait for workers that did not come back")
}

func TestReservedScratchNodeSetsChecksEveryReservedScratchWorkerWithFreshState(t *testing.T) {
	nodeSets := []framework.NodeSetInfo{
		localNVMeTestNodeSet("worker", "1000Gi", 4, localNVMeTestMount("/scratch", "1000Gi")),
		localNVMeTestNodeSet("cpu", "", 2),
	}
	workers := []framework.WorkerInfo{
		localNVMeTestWorker("worker-0", "worker", "DOWN+NOT_RESPONDING"),
		localNVMeTestWorker("worker-1", "worker", "DOWN+NOT_RESPONDING"),
		localNVMeTestWorker("cpu-0", "cpu", "IDLE"),
	}
	nodes := []framework.SlurmNodeInfo{
		{Name: "worker-0", State: "IDLE+RESERVED"}, {Name: "worker-1", State: "IDLE+RESERVED"}, {Name: "cpu-0", State: "IDLE+RESERVED"},
	}
	pods := []framework.WorkerPodInfo{
		localNVMeTestPod("worker-0", "worker", true, true),
		localNVMeTestPod("worker-1", "worker", true, true),
		localNVMeTestPod("cpu-0", "cpu", true, false),
	}

	scratch, err := reservedScratchNodeSets(nodeSets, workers, nodes, pods)

	require.NoError(t, err, "the state recorded at selection is replaced by the fresh one")
	assert.Equal(t, map[string][]string{"worker": {"worker-0", "worker-1"}}, localNVMeTestNames(scratch),
		"only reserved workers of NodeSets with scratch are checked, the other 2 workers of the NodeSet are not looked at")
}

func TestReservedScratchNodeSetsFailsWhenAReservedScratchWorkerCannotBeChecked(t *testing.T) {
	nodeSets := []framework.NodeSetInfo{localNVMeTestNodeSet("worker", "1000Gi", 2, localNVMeTestMount("/scratch", "1000Gi"))}
	workers := []framework.WorkerInfo{
		localNVMeTestWorker("worker-0", "worker", "IDLE"),
		localNVMeTestWorker("worker-1", "worker", "IDLE"),
	}
	nodes := []framework.SlurmNodeInfo{{Name: "worker-0", State: "IDLE+RESERVED"}, {Name: "worker-1", State: "DOWN+NOT_RESPONDING", Reason: "Not responding"}}
	pods := []framework.WorkerPodInfo{localNVMeTestPod("worker-0", "worker", true, true)}

	_, err := reservedScratchNodeSets(nodeSets, workers, nodes, pods)

	assert.ErrorContains(t, err, "NodeSet worker: reserved workers with node-local scratch cannot be checked: worker-1 state=DOWN+NOT_RESPONDING",
		"a reserved worker must not drop out of the check silently")
}

func TestLocalScratchStepReadsOnlyTheReservedWorkers(t *testing.T) {
	runtime := &vmStopStartStepRuntime{
		controller: "NodeName=worker-0 State=IDLE+RESERVED\nNodeName=worker-1 State=IDLE+RESERVED\n",
		kubectl: `{"kind": "List", "items": [` +
			`{"metadata": {"name": "worker-0"}, "spec": {"hostname": "worker-0"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}},` +
			`{"metadata": {"name": "worker-1"}, "spec": {"hostname": "worker-1"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}]}`,
	}
	steps := newVMStopStartTestSteps(runtime)
	steps.nodeSets = []framework.NodeSetInfo{localNVMeTestNodeSet("worker", "", 500)}

	require.NoError(t, steps.localScratchIsMounted(t.Context()))

	assert.Equal(t, []string{
		"controller: scontrol -o show node 'worker-0,worker-1'",
		"kubectl: get pods -n soperator --ignore-not-found -o json worker-0 worker-1",
	}, runtime.commands, "a large cluster must not be read in full for 2 reserved workers")
}

func TestStartVMsKeepsRecoveryForCleanup(t *testing.T) {
	runtime := &vmStopStartStepRuntime{computeInstanceRuntime: computeInstanceRuntime{
		operations: map[string][]string{
			"op-start-instance-worker-0": {`{"id":"op-start-instance-worker-0","finished_at":"2026-11-12T10:00:00Z","status":{}}`},
			"op-start-instance-worker-1": {`{"id":"op-start-instance-worker-1","finished_at":"2026-11-12T10:00:00Z","status":{}}`},
		},
		states: map[string][]string{"instance-worker-0": {"RUNNING"}, "instance-worker-1": {"RUNNING"}},
	}}
	steps := newVMStopStartTestSteps(runtime)
	steps.workersDisrupted = true

	require.NoError(t, steps.startVMs(t.Context()))

	assert.True(t, steps.workersDisrupted, "a RUNNING instance does not mean slurmd is back, so cleanup keeps waiting for the workers")
}

func TestDrainedWorkerKeepsDrainReportsAClearedDrain(t *testing.T) {
	reason := vmStopStartDrainReason
	runtime := &vmStopStartStepRuntime{controllerOutputs: map[string]string{"scontrol -o show node ": "NodeName=worker-0 State=IDLE+RESERVED\n"}}
	steps := newVMStopStartTestSteps(runtime)
	steps.drainedWorker = "worker-0"

	assert.ErrorContains(t, steps.drainedWorkerKeepsDrain(t.Context()), "the stop-start cleared the manual drain of worker worker-0")

	runtime.controllerOutputs["scontrol -o show node "] = "NodeName=worker-0 State=IDLE+DRAIN+RESERVED Reason=" + reason + " [root@2026-11-11T10:00:00]\n"
	require.NoError(t, steps.drainedWorkerKeepsDrain(t.Context()))
}

func TestVMStopStartCleanupResumesOnlyItsOwnDrainBeforeWaiting(t *testing.T) {
	reason := vmStopStartDrainReason
	runtime := &vmStopStartStepRuntime{
		computeInstanceRuntime: computeInstanceRuntime{states: map[string][]string{
			"instance-worker-0": {"RUNNING"},
			"instance-worker-1": {"RUNNING"},
		}},
		controllerOutputs: map[string]string{
			"scontrol show node 'worker-0'": "NodeName=worker-0 State=IDLE+DRAIN+RESERVED Reason=" + reason + " [root@2026-11-11T10:00:00]",
			"scontrol -o show node ":        "NodeName=worker-0 State=IDLE+RESERVED\nNodeName=worker-1 State=IDLE+RESERVED\n",
		},
	}
	steps := newVMStopStartTestSteps(runtime)
	steps.workersDisrupted = true
	steps.drainedWorker = "worker-0"

	steps.CleanupAndReset(t.Context())

	resume := slices.Index(runtime.commands, "controller: scontrol update nodename='worker-0' state=resume")
	wait := slices.Index(runtime.commands, "controller: scontrol -o show node 'worker-0,worker-1'")
	require.NotEqual(t, -1, resume)
	require.NotEqual(t, -1, wait)
	assert.Less(t, resume, wait, "a drained worker never becomes usable, so the drain is resumed before the wait")

	runtime = &vmStopStartStepRuntime{controllerOutputs: map[string]string{
		"scontrol show node 'worker-0'": "NodeName=worker-0 State=IDLE+DRAIN Reason=somebody else's drain",
	}}
	steps = newVMStopStartTestSteps(runtime)
	steps.drainedWorker = "worker-0"
	steps.CleanupAndReset(t.Context())
	assert.NotContains(t, runtime.commands, "controller: scontrol update nodename='worker-0' state=resume",
		"a drain with another reason belongs to someone else")
}

func TestStopVMsFailsWithTheComputeErrorAndKeepsOwnership(t *testing.T) {
	runtime := &vmStopStartStepRuntime{computeInstanceRuntime: computeInstanceRuntime{operations: map[string][]string{
		"op-stop-instance-worker-0": {`{"id":"op-stop-instance-worker-0","finished_at":"2026-11-12T10:00:00Z","status":{}}`},
		"op-stop-instance-worker-1": {`{"id":"op-stop-instance-worker-1","description":"Stop Instance","resource_id":"instance-worker-1",` +
			`"finished_at":"2026-11-12T10:00:00Z","status":{"code":9,"message":"instance is being maintained"}}`},
	}}}
	steps := newVMStopStartTestSteps(runtime)

	err := steps.stopVMs(t.Context())

	assert.ErrorContains(t, err, "Compute operation op-stop-instance-worker-1 (Stop Instance of instance-worker-1) failed with code 9: instance is being maintained")
	assert.True(t, steps.workersDisrupted, "cleanup must start whatever the scenario tried to stop")
	assert.NotContains(t, runtime.calls, "nebius compute instance get --id instance-worker-0 --format json",
		"a failed operation ends the step before the instance state wait")
}

func TestVMStopStartCleanupWaitsForEveryInFlightStopBeforeReadingStates(t *testing.T) {
	inFlight := "nebius compute instance operation get --id op-stop-instance-worker-0 --format json"
	runtime := &vmStopStartStepRuntime{
		computeInstanceRuntime: computeInstanceRuntime{
			operations: map[string][]string{
				"op-stop-instance-worker-1": {`{"id":"op-stop-instance-worker-1","finished_at":"2026-11-12T10:00:00Z",` +
					`"status":{"code":13,"message":"internal error"}}`},
				"op-stop-instance-worker-0": {
					`{"id":"op-stop-instance-worker-0"}`,
					`{"id":"op-stop-instance-worker-0","finished_at":"2026-11-12T10:00:00Z","status":{}}`,
				},
			},
			states: map[string][]string{"instance-worker-0": {"STOPPED", "RUNNING"}, "instance-worker-1": {"RUNNING"}},
		},
		controller: "NodeName=worker-0 State=IDLE+RESERVED\nNodeName=worker-1 State=IDLE+RESERVED\n",
	}
	steps := newVMStopStartTestSteps(runtime)
	steps.workersDisrupted = true
	steps.operations = []string{"op-stop-instance-worker-1", "op-stop-instance-worker-0"}

	steps.CleanupAndReset(t.Context())

	lastInFlightPoll, inFlightPolls := -1, 0
	for i, call := range runtime.calls {
		if call == inFlight {
			lastInFlightPoll, inFlightPolls = i, inFlightPolls+1
		}
	}
	firstState := slices.Index(runtime.calls, "nebius compute instance get --id instance-worker-0 --format json")
	require.NotEqual(t, -1, firstState)
	assert.Equal(t, 2, inFlightPolls, "the in-flight stop is polled until it finishes")
	assert.Less(t, lastInFlightPoll, firstState,
		"a failed stop of one instance must not end the wait for a stop still in flight on another")
	assert.Contains(t, runtime.calls, "nebius compute instance start --id instance-worker-0 --async --format json")
}

func vmStopStartRecoveredNodes(output string) string {
	if strings.Contains(output, "NodeName=") && !strings.Contains(output, "SlurmdStartTime=") {
		output = strings.ReplaceAll(output, "State=", "SlurmdStartTime=2026-12-10T12:00:00 State=")
	}
	return output
}
