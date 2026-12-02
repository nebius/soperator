package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func TestMemoryPressureJobsRequestAllConfiguredMemory(t *testing.T) {
	for _, execution := range []string{"native", "Enroot", "Docker"} {
		t.Run(execution, func(t *testing.T) {
			runtime := &memoryStartupRuntime{}
			opts := memoryPressureJobOptions("worker-cpu-0", "/artifacts/memory", execution, "owned-label", "sopmem-12345678")
			_, err := framework.NewSlurmClient(runtime).SubmitBatch(t.Context(), opts)
			require.NoError(t, err)
			command := strings.Join(runtime.commands, "\n")
			assert.Contains(t, command, "--mem=0")
			assert.NotContains(t, command, "--mem=1G")
			assert.Contains(t, command, "worker-cpu-0")
			assert.Equal(t, 1, opts.Nodes)
			assert.Equal(t, []string{"worker-cpu-0"}, opts.Nodelist)
		})
	}
}

func TestMemoryUsesLiveConfiguredLimits(t *testing.T) {
	for _, limit := range []int64{2 << 30, 112 << 30, 1435 << 30} {
		state := memoryTestSnapshot()
		state.Maximum = strconv.FormatInt(limit, 10)
		require.NoError(t, validateMemoryLimit(state, limit))
		state.Maximum = "1073741824"
		require.Error(t, validateMemoryLimit(state, limit), "a leftover 1GiB limit must not pass")
	}
	for _, test := range []struct{ limit, current, want int64 }{
		{112 << 30, 0, 28 << 30},
		{112 << 30, 110 << 30, 1 << 30},
		{8 << 20, 6 << 20, 1 << 20},
	} {
		actual, err := memoryBelowBytes(test.limit, test.current)
		require.NoError(t, err)
		assert.Equal(t, test.want, actual)
	}
	for _, current := range []int64{-1, 8 << 30, 9 << 30} {
		_, err := memoryBelowBytes(8<<30, current)
		require.Error(t, err)
	}
}

func TestMemoryBelowLimitUsesEventDeltas(t *testing.T) {
	ready := memoryWorkload{PID: 1, StartTicks: "123", Name: "sopmem-12345678"}
	workload := ready
	workload.Allocated, workload.HeldSeconds = memoryTestLimit/4, 3
	before, after := memoryTestSnapshot(), memoryTestSnapshot()
	before.Events["oom"], before.Events["oom_kill"] = 7, 3
	after.Events["oom"], after.Events["oom_kill"] = 7, 3
	require.NoError(t, validateMemoryBelow(workload, ready, before, after, workload.Allocated))
	after.Events["oom_kill"]++
	require.Error(t, validateMemoryBelow(workload, ready, before, after, workload.Allocated))
}

func TestMemoryRejectsCollateralOOMVictims(t *testing.T) {
	observation := memoryTestOOM()
	observation.After.Events["oom_kill"]++
	require.NoError(t, validateMemoryOOM(observation, observation.Before.Cgroup, memoryTestLimit), "kernel records decide whether repeated kill events have distinct victims")
	before, after := memoryTestHost(), memoryTestHostAfter()
	after.OOMMessages[0].Message = strings.ReplaceAll(after.OOMMessages[0].Message, "oom_memcg=/slurm/job_42", "oom_memcg=/slurm")
	require.NoError(t, validateMemoryHost(before, after, "/sys/fs/cgroup/slurm", "/slurm/job_42/step_0/user", "sopmem-12345678"), "an ancestor may enforce an all-memory allocation")
	for _, change := range []func(*memoryHost){
		func(h *memoryHost) {
			h.OOMMessages[0].Message = strings.ReplaceAll(h.OOMMessages[0].Message, "task=sopmem-12345678", "task=sshd")
		},
		func(h *memoryHost) {
			h.OOMMessages[1].Message = strings.ReplaceAll(h.OOMMessages[1].Message, "(sopmem-12345678)", "(kubelet)")
		},
		func(h *memoryHost) {
			h.OOMMessages[0].Message = strings.ReplaceAll(h.OOMMessages[0].Message, "task_memcg=/slurm/job_42/step_0/user", "task_memcg=/slurm/job_43/step_0/user")
		},
	} {
		var invalid memoryHost
		data, err := json.Marshal(after)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &invalid))
		change(&invalid)
		require.Error(t, validateMemoryHost(before, invalid, "/sys/fs/cgroup/slurm", "/slurm/job_42/step_0/user", "sopmem-12345678"))
	}
}

type memorySSHRuntime struct {
	framework.Runtime
	output   string
	args     [][]string
	commands []string
	err      error
}

func (r *memorySSHRuntime) Kubectl() framework.ArgsScope {
	return framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
		r.args = append(r.args, args)
		return "0\n", r.err
	})
}
func (r *memorySSHRuntime) Worker(framework.WorkerInfo) framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.commands = append(r.commands, command)
		return "0\n", r.err
	})
}

func TestMemoryRootLoginSSHPinsSelectedPod(t *testing.T) {
	runtime := &memorySSHRuntime{}
	family := NewMemoryIsolation(nil, runtime, nil, nil, nil)
	family.sshNode = "login"
	family.pod = framework.WorkerPodInfo{PodName: "login-1"}
	require.NoError(t, family.checkSSH(t.Context()))
	require.Len(t, runtime.args, 1)
	assert.Equal(t, []string{"exec", "-n", framework.SoperatorNamespace, "login-1", "-c", "sshd", "--", "chroot", "/mnt/jail", "bash", "-lc", rootLoginSSHCommand("id -u")}, runtime.args[0])
}

func TestMemorySSHLaunchDoesNotRetryUncertainFailure(t *testing.T) {
	runtime := &memorySSHRuntime{err: errors.New("unexpected EOF")}
	family := NewMemoryIsolation(nil, runtime, nil, nil, nil)
	family.sshNode = "worker"
	family.workdir = "/artifacts/memory ' $(touch escaped)"
	family.pressureName = "sopmem-12345678"
	require.ErrorContains(t, family.launchSSH(t.Context()), "unexpected EOF")
	require.Len(t, runtime.commands, 1)
	assert.Contains(t, runtime.commands[0], "supervise")
	assert.Contains(t, runtime.commands[0], framework.ShellQuote(family.workdir))
}

func TestMemorySSHCleanupStopsOwnedProcessesAfterCancellation(t *testing.T) {
	for _, status := range []string{"[]", "[123]"} {
		runtime := &memoryCleanupRuntime{status: status}
		family := NewMemoryIsolation(nil, runtime, framework.NewSlurmClient(runtime), nil, nil)
		family.sshNode = "worker"
		family.worker = framework.WorkerInfo{Name: "worker-0"}
		family.workdir = "/artifacts/memory"
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := cleanupStepFamily(ctx, family)
		if status == "[]" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, "condition pending")
		}
		commands := strings.Join(runtime.commands, "\n")
		assert.Contains(t, commands, "supervisor.stop")
		assert.Contains(t, commands, " status ")
		if status == "[]" {
			assert.Contains(t, commands, "rm -f --")
		} else {
			assert.NotContains(t, commands, "rm -f --")
		}
	}
}

func TestMemoryHostProbeIgnoresTransientSSHSessions(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is unavailable")
	}
	fixture := filepath.Join(t.TempDir(), "host.py")
	require.NoError(t, os.WriteFile(fixture, []byte(memoryHostProbe), 0600))
	harness := `import importlib.util, pathlib, sys, tempfile
spec = importlib.util.spec_from_file_location("host", sys.argv[1])
host = importlib.util.module_from_spec(spec)
spec.loader.exec_module(host)
with tempfile.TemporaryDirectory() as directory:
    root = pathlib.Path(directory)
    for pid, parent, comm, command in [(1, 0, "sshd", "sshd: listener"), (2, 1, "sshd", "sshd: root@notty"), (3, 1, "python3", "python3")]:
        entry = root / str(pid)
        entry.mkdir()
        (entry / "comm").write_text(comm)
        (entry / "cmdline").write_bytes(command.encode())
        (entry / "stat").write_text(str(pid) + " (" + comm + ") " + " ".join(["S", str(parent)] + ["0"] * 17 + ["123"]))
    assert host.service_processes(root) == {"1": {"command": "sshd", "start_ticks": "123"}}
`
	output, err := exec.CommandContext(t.Context(), python, "-B", "-c", harness, fixture).CombinedOutput()
	require.NoError(t, err, string(output))
}

func (r *memorySSHRuntime) WorkerPod(framework.WorkerPodInfo) framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.commands = append(r.commands, command)
		return r.output, r.err
	})
}

func TestMemoryLocatesContainerWorkloadThroughHostPIDNamespace(t *testing.T) {
	runtime := &memorySSHRuntime{output: `{"pid":300,"start_ticks":"123","task_cgroup":"/system.slice/slurmstepd.scope/s8G5M22WGXB100/step_0/user"}`}
	family := NewMemoryIsolation(nil, runtime, nil, nil, nil)
	family.execution = "Enroot"
	family.workdir = "/artifacts/memory"
	family.health = memoryTestHealth()
	family.health.Pod.Spec.Containers = []corev1.Container{{Name: "slurmd", VolumeMounts: []corev1.VolumeMount{{Name: "host", MountPath: "/host-root"}}}}
	family.health.Pod.Spec.Volumes = []corev1.Volume{{Name: "host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}}}}
	process, err := family.locateWorkload(t.Context(), "target", "123")
	require.NoError(t, err)
	assert.Equal(t, 300, process.PID)
	require.Len(t, runtime.commands, 1)
	assert.Contains(t, runtime.commands[0], "chroot '/host-root' nsenter -t 1 -m -u -i -n")
	assert.Contains(t, runtime.commands[0], "python3 -c")
}

func TestMemoryCleanupChecksHostVisibleContainerTasks(t *testing.T) {
	runtime := &memoryCleanupRuntime{}
	family := NewMemoryIsolation(nil, runtime, framework.NewSlurmClient(runtime), nil, nil)
	family.worker = framework.WorkerInfo{Name: "worker-0"}
	family.workdir = "/artifacts/memory"
	family.health = memoryTestHealth()
	family.health.Pod.Spec.Containers = []corev1.Container{{Name: "slurmd", VolumeMounts: []corev1.VolumeMount{{Name: "host", MountPath: "/host-root"}}}}
	family.health.Pod.Spec.Volumes = []corev1.Volume{{Name: "host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}}}}
	require.NoError(t, cleanupStepFamily(t.Context(), family))
	command := strings.Join(runtime.commands, "\n")
	assert.Contains(t, command, "chroot '/host-root' nsenter -t 1 -m -u -i -n")
	assert.Contains(t, command, " status ")
}

type memoryObservationRuntime struct {
	framework.Runtime
	commands []string
	state    memorySnapshot
	observer memoryObservation
}

func (r *memoryObservationRuntime) Jail() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.commands = append(r.commands, command)
		var value any
		switch {
		case strings.Contains(command, " snapshot "):
			value = r.state
		case strings.Contains(command, "observer.json"):
			value = r.observer
		default:
			return "", nil
		}
		data, err := json.Marshal(value)
		return string(data), err
	})
}
func (r *memoryObservationRuntime) WorkerPod(framework.WorkerPodInfo) framework.CommandScope {
	return r.Jail()
}

func TestMemoryRootObservationUsesPersistentCgroupCounters(t *testing.T) {
	runtime := &memoryObservationRuntime{state: memoryTestSnapshot()}
	family := NewMemoryIsolation(nil, runtime, nil, nil, nil)
	family.sshNode = "worker"
	family.initial = runtime.state
	family.limit = memoryTestLimit
	family.workdir = "/artifacts/memory"
	require.NoError(t, family.allocateBeyond(t.Context()))
	assert.NotContains(t, strings.Join(runtime.commands, "\n"), " observe ")
	runtime.state.Events["oom"], runtime.state.Events["oom_kill"], runtime.state.Events["oom_group_kill"] = 1, 5, 1
	observation, done, err := family.readObservation(t.Context())
	require.NoError(t, err)
	require.True(t, done)
	assert.Zero(t, observation.Before.Events["oom_kill"], "the baseline must survive the remote group OOM")
	require.NoError(t, validateMemoryOOM(observation, family.initial.Cgroup, memoryTestLimit))
	assert.Equal(t, int64(5), observation.After.Events["oom_kill"])
	assert.Equal(t, int64(1), observation.After.Events["oom_group_kill"])
}

func TestMemoryJobObservationWaitsForIndependentObserver(t *testing.T) {
	runtime := &memoryObservationRuntime{observer: memoryTestOOM()}
	family := NewMemoryIsolation(nil, runtime, nil, nil, nil)
	runtime.observer.Finished = false
	_, done, err := family.readObservation(t.Context())
	require.NoError(t, err)
	assert.False(t, done)
	runtime.observer.Finished = true
	_, done, err = family.readObservation(t.Context())
	require.NoError(t, err)
	assert.True(t, done)
	assert.NotContains(t, strings.Join(runtime.commands, "\n"), " snapshot ")
}

func TestMemoryHostDeduplicatesKernelVictimsByPID(t *testing.T) {
	before, after := memoryTestHost(), memoryTestHostAfter()
	after.LastSequence = 103
	duplicate := after.OOMMessages[1]
	duplicate.Sequence = 103
	after.OOMMessages = append(after.OOMMessages, duplicate)
	require.NoError(t, validateMemoryHost(before, after, memoryTestSnapshot().Cgroup, "/slurm/job_42/step_0/user", "sopmem-12345678"))
	after.OOMMessages[2].Message = strings.ReplaceAll(duplicate.Message, "process 300", "process 301")
	require.Error(t, validateMemoryHost(before, after, memoryTestSnapshot().Cgroup, "/slurm/job_42/step_0/user", "sopmem-12345678"))
}
