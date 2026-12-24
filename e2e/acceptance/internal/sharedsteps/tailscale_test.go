package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func TestValidateUnauthenticatedTailscaleStatus(t *testing.T) {
	for name, test := range map[string]struct {
		status  tailscaleStatus
		wantErr string
	}{
		"valid": {
			status: tailscaleStatus{
				TUN:          true,
				BackendState: "NeedsLogin",
				AuthURL:      "https://login.tailscale.com/a/example",
			},
		},
		"wrong backend state": {
			status:  tailscaleStatus{TUN: true, BackendState: "Running", AuthURL: "https://login.tailscale.com/a/example"},
			wantErr: "expected NeedsLogin",
		},
		"missing auth URL": {
			status:  tailscaleStatus{TUN: true, BackendState: "NeedsLogin"},
			wantErr: "AuthURL is empty",
		},
		"userspace networking": {
			status:  tailscaleStatus{BackendState: "NeedsLogin", AuthURL: "https://login.tailscale.com/a/example"},
			wantErr: "not using the kernel TUN device",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := validateUnauthenticatedTailscaleStatus(test.status)
			if test.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, test.wantErr)
		})
	}
}

type tailscaleRecoveryRuntime struct {
	framework.Runtime
	pod       corev1.Pod
	pods      []corev1.Pod
	deleteErr error
	waitErr   error
	reads     int
}

func (r *tailscaleRecoveryRuntime) Logf(string, ...any) {}
func (r *tailscaleRecoveryRuntime) Kubectl() framework.ArgsScope {
	return framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if args[0] == "delete" {
			return "", r.deleteErr
		}
		r.reads++
		if len(r.pods) > 0 {
			r.pod, r.pods = r.pods[0], r.pods[1:]
		}
		data, err := json.Marshal(r.pod)
		return string(data), err
	})
}
func (r *tailscaleRecoveryRuntime) WaitFor(ctx context.Context, _ string, _, _ time.Duration, condition func(context.Context) (bool, error)) error {
	if r.waitErr != nil {
		err := r.waitErr
		r.waitErr = nil
		return err
	}
	attempts := max(1, len(r.pods))
	var lastErr error
	for range attempts {
		done, err := condition(ctx)
		if done && err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func TestTailscaleCleanupRecoversLoginAfterFailedRestart(t *testing.T) {
	for _, test := range []struct {
		name, uid  string
		deleteErr  error
		ready      bool
		cleanupErr bool
		reads      int
	}{
		{"replacement after failed wait", "replacement", nil, true, false, 1},
		{"rejected delete leaves original healthy", "original", &framework.CommandError{Name: "kubectl", Err: errors.New("exit status 1"), Stderr: "Error from server (Forbidden): delete denied"}, true, false, 0},
		{"opaque failure does not prove rejection", "original", errors.New("delete failed"), true, true, 1},
		{"ambiguous delete still requires replacement", "original", context.DeadlineExceeded, true, true, 1},
		{"replacement still unhealthy", "replacement", nil, false, true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			runtime := &tailscaleRecoveryRuntime{deleteErr: test.deleteErr, waitErr: errors.New("restart observation interrupted"),
				pod: corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "login-0", UID: types.UID(test.uid)},
					Spec:   corev1.PodSpec{InitContainers: []corev1.Container{{Name: "tailscale", RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways)}}},
					Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}}
			if !test.ready {
				runtime.pod.Status.Conditions = nil
			}
			step := NewTailscale(nil, runtime, framework.NewKubectlClient(runtime))
			step.loginPods = []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "login-0", UID: "original"}}}
			step.stateSecretUIDs = map[string]types.UID{"login-0": "secret"}
			ctx, cancel := context.WithCancel(framework.WithWorkerCleanup(t.Context()))
			require.Error(t, step.restartOneTailscaleLoginPod(ctx))
			// Cleanup must recover even when the scenario's own context is cancelled.
			cancel()
			runtime.waitErr = nil
			step.CleanupAndReset(context.WithoutCancel(ctx))
			cleanupErr := framework.FinishWorkerReservation(context.WithoutCancel(ctx), runtime)
			if test.cleanupErr {
				require.ErrorContains(t, cleanupErr, "recover Tailscale login pod")
			} else {
				require.NoError(t, cleanupErr)
			}
			require.Equal(t, test.reads, runtime.reads)
			step.CleanupAndReset(context.WithoutCancel(ctx))
			require.Equal(t, test.reads, runtime.reads)
		})
	}
}

func TestTailscaleCleanupWaitsForAmbiguousDeletionToSettle(t *testing.T) {
	original := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "login-0", UID: "original"},
		Spec:   corev1.PodSpec{InitContainers: []corev1.Container{{Name: "tailscale", RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways)}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	terminating := *original.DeepCopy()
	terminating.DeletionTimestamp = ptr.To(metav1.Now())
	replacement := *original.DeepCopy()
	replacement.UID = "replacement"
	runtime := &tailscaleRecoveryRuntime{deleteErr: context.DeadlineExceeded, pods: []corev1.Pod{original, terminating, replacement}}
	step := NewTailscale(nil, runtime, framework.NewKubectlClient(runtime))
	step.loginPods = []corev1.Pod{original}
	step.stateSecretUIDs = map[string]types.UID{"login-0": "secret"}
	ctx := framework.WithWorkerCleanup(t.Context())
	require.ErrorIs(t, step.restartOneTailscaleLoginPod(ctx), context.DeadlineExceeded)
	step.CleanupAndReset(ctx)
	require.NoError(t, framework.FinishWorkerReservation(ctx, runtime))
	require.Equal(t, 3, runtime.reads)
}

func TestTailscaleDeleteRequiresProofOfRejection(t *testing.T) {
	for _, test := range []struct {
		name, stderr, output string
		err                  error
		want                 bool
	}{
		{name: "forbidden", stderr: "Error from server (Forbidden): delete denied", want: true},
		{name: "invalid request", stderr: "Error from server (BadRequest): invalid delete", want: true},
		{name: "server timeout", stderr: "Error from server (Timeout): request timed out"},
		{name: "connection lost", stderr: "error: unexpected EOF"},
		{name: "partial acknowledgement", output: "pod deleted", stderr: "Error from server (Forbidden): delete denied"},
		{name: "cancelled", err: context.Canceled, stderr: "Error from server (Forbidden): delete denied"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cause := test.err
			if cause == nil {
				cause = errors.New("exit status 1")
			}
			err := &framework.CommandError{Name: "kubectl", Err: cause, Stderr: test.stderr}
			require.Equal(t, test.want, tailscaleDeleteRejected(test.output, err))
		})
	}
	require.False(t, tailscaleDeleteRejected("", errors.New("Error from server (Forbidden): opaque runtime error")))
}

func TestValidateTailscaleSidecar(t *testing.T) {
	restartAlways := corev1.ContainerRestartPolicyAlways
	for name, test := range map[string]struct {
		pod     corev1.Pod
		wantErr string
	}{
		"valid": {
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "login-0"},
				Spec: corev1.PodSpec{InitContainers: []corev1.Container{{
					Name:          tailscaleContainerName,
					RestartPolicy: &restartAlways,
				}}},
			},
		},
		"missing": {
			pod:     corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "login-0"}},
			wantErr: "has no Tailscale init container",
		},
		"not restartable": {
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "login-0"},
				Spec: corev1.PodSpec{InitContainers: []corev1.Container{{
					Name: tailscaleContainerName,
				}}},
			},
			wantErr: "does not use restartPolicy=Always",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := validateTailscaleSidecar(test.pod)
			if test.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, test.wantErr)
		})
	}
}
