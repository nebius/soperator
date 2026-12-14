package sharedsteps

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func TestRestartedWorkerFinalObservation(t *testing.T) {
	const readyPod = `{"metadata":{"name":"worker-0","uid":"replacement"},"status":{"phase":"Running",` +
		`"conditions":[{"type":"Ready","status":"True"}],` +
		`"initContainerStatuses":[{"name":"worker-init","restartCount":4}]}}`

	for _, name := range []string{"fresh registration", "query times out"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				var reads int
				runtime := &healthCheckReplacementRuntime{}
				runtime.kubectl = framework.NewArgsScope(func(ctx context.Context, _ ...string) (string, error) {
					reads++
					if reads == 1 || reads >= 3 && name == "fresh registration" {
						return readyPod, nil
					}
					<-ctx.Done()
					return "", ctx.Err()
				})
				runtime.controller = framework.NewCommandScope(func(_ context.Context, _ string) (string, error) {
					if time.Since(started) >= 4*time.Minute+55*time.Second {
						return "NodeName=worker-0 State=IDLE SlurmdStartTime=2026-12-11T12:05:00", nil
					}
					return "NodeName=worker-0 State=IDLE+NOT_RESPONDING SlurmdStartTime=2026-12-11T12:00:00", nil
				})
				steps := NewSystemChecks(runtime, framework.NewSlurmClient(runtime), framework.NewKubectlClient(runtime), nil)
				steps.workerPod.ObjectMeta = metav1.ObjectMeta{Name: "worker-0", UID: "old-pod"}
				steps.restartedWorkerPodUID = "old-pod"
				steps.worker = framework.WorkerInfo{Name: "worker-0", SlurmNode: framework.SlurmNodeInfo{
					SlurmdStartTime: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC),
				}}
				steps.libslurmProbeResults = make(chan libslurmProbeResult)

				err := steps.theRestartedWorkerPodIsReady(t.Context())
				if name == "fresh registration" {
					require.NoError(t, err)
					require.Less(t, time.Since(started), 5*time.Minute)
					return
				}
				require.Equal(t, 5*time.Minute, time.Since(started))
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.ErrorContains(t, err, "budget=5m0s")
				require.ErrorContains(t, err, "uid=replacement phase=Running ready=true")
				require.ErrorContains(t, err, "worker-init(restarts=4")
				require.ErrorContains(t, err, "SlurmState=IDLE+NOT_RESPONDING")
				require.ErrorContains(t, err, "lastQueryError=get pod soperator/worker-0")
			})
		})
	}
}
