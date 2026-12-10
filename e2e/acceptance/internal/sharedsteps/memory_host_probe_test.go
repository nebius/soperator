package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

type memoryHostProbeRuntime struct {
	framework.Runtime
	pod            corev1.Pod
	phase          corev1.PodPhase
	createErr      error
	deleteErr      error
	calls          [][]string
	workerCommands []string
	events         []string
}

func memoryHostProbeOutput(command string) string {
	if strings.Contains(command, " locate ") {
		return `{"pid":123,"start_ticks":"456","task_cgroup":"/slurm/job_42/step_0/user/task_0"}`
	}
	return `MEMORY_HOST={"boot_id":"host","last_sequence":99}`
}

func (r *memoryHostProbeRuntime) Kubectl() framework.ArgsScope {
	return framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		r.calls = append(r.calls, args)
		switch args[0] {
		case "create":
			manifest, err := os.ReadFile(args[2])
			if err != nil {
				return "", err
			}
			if err := json.Unmarshal(manifest, &r.pod); err != nil {
				return "", err
			}
			return "", r.createErr
		case "get":
			pod := r.pod
			pod.Status = memoryTestHealth().Pod.Status
			if r.phase != "" {
				pod.Status.Phase = r.phase
			}
			data, err := json.Marshal(pod)
			return string(data), err
		case "exec":
			return memoryHostProbeOutput(args[len(args)-1]), nil
		case "delete":
			r.events = append(r.events, "delete")
			return "", r.deleteErr
		default:
			return "", fmt.Errorf("unexpected kubectl call: %v", args)
		}
	})
}

func (r *memoryHostProbeRuntime) WorkerPod(framework.WorkerPodInfo) framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		r.workerCommands = append(r.workerCommands, command)
		return memoryHostProbeOutput(command), nil
	})
}

func (r *memoryHostProbeRuntime) Logf(format string, args ...any) {
	if strings.HasPrefix(format, "Finish reservation=") {
		r.events = append(r.events, "finish")
	}
}

func (*memoryHostProbeRuntime) WaitFor(ctx context.Context, _ string, _, _ time.Duration, condition func(context.Context) (bool, error)) error {
	done, err := condition(ctx)
	if err == nil && !done {
		return errors.New("condition pending")
	}
	return err
}

func newMemoryHostProbeTest(t *testing.T, runtime *memoryHostProbeRuntime) *MemoryIsolation {
	t.Helper()
	s := NewMemoryIsolation(nil, runtime, nil, framework.NewKubectlClient(runtime), nil)
	s.worker = framework.WorkerInfo{Name: "worker-cpu-0"}
	s.health.Pod.Spec = corev1.PodSpec{
		NodeName:         "selected-host",
		Containers:       []corev1.Container{{Name: "slurmd", Image: "worker:existing"}},
		ImagePullSecrets: []corev1.LocalObjectReference{{Name: "registry"}},
	}
	s.artifacts.RunnerDir = t.TempDir()
	return s
}

func TestMemoryHostProbePreservesExistingWorkerMount(t *testing.T) {
	for _, source := range []string{"/", "/run/nvidia/driver"} {
		t.Run(source, func(t *testing.T) {
			runtime := &memoryHostProbeRuntime{}
			s := newMemoryHostProbeTest(t, runtime)
			s.health.Pod.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "root", MountPath: "/host-root"}}
			s.health.Pod.Spec.Volumes = []corev1.Volume{{Name: "root", VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: source},
			}}}
			require.NoError(t, s.prepareHostProbe(t.Context()))
			host, err := s.readHost(t.Context(), 27)
			require.NoError(t, err)
			assert.Equal(t, "host", host.BootID)
			require.Len(t, runtime.workerCommands, 1)
			assert.Contains(t, runtime.workerCommands[0], "chroot '/host-root' nsenter -t 1 -m -u -i -n")
			assert.Contains(t, runtime.workerCommands[0], "27")
			require.NoError(t, cleanupStepFamily(t.Context(), s))
			assert.Empty(t, runtime.calls)
		})
	}
}

func TestMemoryHostProbeWithoutWorkerMountUsesOnePodOnSelectedHost(t *testing.T) {
	runtime := &memoryHostProbeRuntime{}
	s := newMemoryHostProbeTest(t, runtime)
	require.NoError(t, s.prepareHostProbe(t.Context()))
	assert.Equal(t, "selected-host", runtime.pod.Spec.NodeName)
	assert.Equal(t, framework.SoperatorNamespace, runtime.pod.Namespace)
	assert.True(t, runtime.pod.Spec.HostPID)
	require.Len(t, runtime.pod.Spec.Containers, 1)
	container := runtime.pod.Spec.Containers[0]
	assert.Equal(t, "worker:existing", container.Image)
	assert.Equal(t, corev1.PullIfNotPresent, container.ImagePullPolicy)
	assert.Equal(t, s.health.Pod.Spec.ImagePullSecrets, runtime.pod.Spec.ImagePullSecrets)
	require.NotNil(t, container.SecurityContext)
	require.NotNil(t, container.SecurityContext.Privileged)
	assert.True(t, *container.SecurityContext.Privileged)
	assert.Equal(t, int64(0), *container.SecurityContext.RunAsUser)
	require.Len(t, container.VolumeMounts, 1)
	assert.Equal(t, "/host", container.VolumeMounts[0].MountPath)
	assert.True(t, container.VolumeMounts[0].ReadOnly)
	require.Len(t, runtime.pod.Spec.Volumes, 1)
	assert.Equal(t, container.VolumeMounts[0].Name, runtime.pod.Spec.Volumes[0].Name)
	assert.Equal(t, "/", runtime.pod.Spec.Volumes[0].HostPath.Path)
	for _, since := range []int64{-1, 27} {
		host, err := s.readHost(t.Context(), since)
		require.NoError(t, err)
		assert.Equal(t, int64(99), host.LastSequence)
		call := runtime.calls[len(runtime.calls)-1]
		assert.Equal(t, []string{"exec", "-n", framework.SoperatorNamespace, runtime.pod.Name, "-c", "probe", "--",
			"chroot", "/host", "nsenter", "-t", "1", "-m", "-u", "-i", "-n", "bash", "-c"}, call[:len(call)-1])
		assert.True(t, strings.HasSuffix(call[len(call)-1], fmt.Sprint(" ", since)))
	}
	assert.Empty(t, runtime.workerCommands)
	require.NoError(t, cleanupStepFamily(t.Context(), s))
	require.Len(t, runtime.calls, 5, "one create, one readiness read, two probes and one delete")
	assert.Equal(t, []string{"delete", "pod", runtime.pod.Name, "-n", framework.SoperatorNamespace,
		"--ignore-not-found", "--wait=true", "--timeout=60s"}, runtime.calls[4])
	assert.Empty(t, s.hostProbePod)
	require.NoError(t, cleanupStepFamily(t.Context(), s))
	assert.Len(t, runtime.calls, 5, "cleanup remains idempotent")
}

func TestMemoryHostProbeLocatesWorkloadThroughSelectedHost(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
	}{
		{name: "fallback pod"},
		{name: "CPU host mount", source: "/"},
		{name: "GPU driver mount", source: "/run/nvidia/driver"},
	} {
		t.Run(test.name, func(t *testing.T) {
			runtime := &memoryHostProbeRuntime{}
			s := newMemoryHostProbeTest(t, runtime)
			s.workdir = "/artifacts/memory"
			if test.source != "" {
				s.health.Pod.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "root", MountPath: "/host-root"}}
				s.health.Pod.Spec.Volumes = []corev1.Volume{{Name: "root", VolumeSource: corev1.VolumeSource{
					HostPath: &corev1.HostPathVolumeSource{Path: test.source},
				}}}
			}
			require.NoError(t, s.prepareHostProbe(t.Context()))
			_, err := s.readHost(t.Context(), -1)
			require.NoError(t, err)
			process, err := s.locateWorkload(t.Context(), "target", "456")
			require.NoError(t, err)
			assert.Equal(t, 123, process.PID)
			assert.Equal(t, "456", process.StartTicks)
			assert.Equal(t, "/slurm/job_42/step_0/user/task_0", process.TaskCgroup)
			if test.source == "" {
				call := runtime.calls[len(runtime.calls)-1]
				assert.Equal(t, []string{"exec", "-n", framework.SoperatorNamespace, s.hostProbePod, "-c", "probe", "--",
					"chroot", "/host", "nsenter", "-t", "1", "-m", "-u", "-i", "-n", "bash", "-c"}, call[:len(call)-1])
				assert.Contains(t, call[len(call)-1], " locate ")
				assert.Empty(t, runtime.workerCommands)
			} else {
				require.Len(t, runtime.workerCommands, 2)
				assert.Contains(t, runtime.workerCommands[1], "chroot '/host-root' nsenter -t 1 -m -u -i -n")
				assert.Contains(t, runtime.workerCommands[1], " locate ")
				assert.Empty(t, runtime.calls)
			}
			require.NoError(t, s.cleanupHostProbe(t.Context()))
		})
	}
}

func TestMemoryHostProbeCleansUpPartialStartupAfterCancellation(t *testing.T) {
	for _, test := range []struct {
		name      string
		createErr error
		phase     corev1.PodPhase
	}{
		{name: "create response lost", createErr: assert.AnError},
		{name: "pod exits", phase: corev1.PodFailed},
		{name: "pod not ready", phase: corev1.PodPending},
	} {
		t.Run(test.name, func(t *testing.T) {
			runtime := &memoryHostProbeRuntime{createErr: test.createErr, phase: test.phase}
			s := newMemoryHostProbeTest(t, runtime)
			err := s.prepareHostProbe(t.Context())
			require.Error(t, err)
			if test.phase == corev1.PodFailed {
				var permanent *framework.PermanentError
				require.ErrorAs(t, err, &permanent)
			}
			require.NotEmpty(t, s.hostProbePod)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			require.NoError(t, cleanupStepFamily(ctx, s))
			assert.Equal(t, "delete", runtime.calls[len(runtime.calls)-1][0])
			assert.Equal(t, runtime.pod.Name, runtime.calls[len(runtime.calls)-1][2])
			assert.Empty(t, s.hostProbePod)
		})
	}
}

func TestMemoryHostProbeCleanupPrecedesReservationFinalization(t *testing.T) {
	runtime := &memoryHostProbeRuntime{deleteErr: assert.AnError}
	s := newMemoryHostProbeTest(t, runtime)
	ctx := framework.WithWorkerReservation(t.Context(), framework.NewReservationManager(), "memory")
	s.ownsReservation = true
	require.NoError(t, s.prepareHostProbe(ctx))
	require.ErrorContains(t, cleanupStepFamily(ctx, s), "delete memory host probe")
	assert.Equal(t, []string{"delete", "finish"}, runtime.events)
	require.ErrorContains(t, framework.FinishWorkerReservation(ctx, runtime), "delete memory host probe")
	assert.Empty(t, s.hostProbePod)
}
