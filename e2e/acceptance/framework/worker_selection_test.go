package framework

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type workerSelectionResult struct {
	workers []WorkerInfo
	err     error
}

func TestAcquirePoweredUpFailsOnUnownedUnhealthyWorkers(t *testing.T) {
	for _, state := range []string{"IDLE+DRAIN", "DOWN", "FAIL"} {
		t.Run(state, func(t *testing.T) {
			runtime := newReservationRuntime()
			runtime.authority.states["worker-0"] = state
			ctx := WithWorkerAcquireTimeout(t.Context(), 20*time.Millisecond)
			ctx = WithWorkerReservation(ctx, NewReservationManager(), t.Name())
			selector := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator")
			_, err := selector.AcquireAllPoweredUp(ctx, "")
			require.ErrorContains(t, err, "state="+state)
			require.NotErrorIs(t, err, context.DeadlineExceeded)
			assert.Empty(t, runtime.authority.leases)
			require.NoError(t, FinishWorkerReservation(ctx, runtime))
		})
	}
}

func TestAcquirePoweredUpWaitsForAnotherOwnersFault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := newReservationRuntime()
		owner := acquireNative(t, runtime, NewReservationManager(), "worker-0")
		runtime.authority.states["worker-0"] = "DOWN"
		ctx := WithWorkerReservation(t.Context(), NewReservationManager(), t.Name())
		selector := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator")
		done := make(chan workerSelectionResult, 1)
		go func() {
			workers, err := selector.AcquireAllPoweredUp(ctx, "")
			done <- workerSelectionResult{workers: workers, err: err}
		}()
		synctest.Wait()
		select {
		case result := <-done:
			t.Fatalf("did not wait for the other owner: %+v", result)
		default:
		}
		runtime.authority.mu.Lock()
		runtime.authority.states["worker-0"] = "IDLE"
		runtime.authority.mu.Unlock()
		require.NoError(t, FinishWorkerReservation(owner, runtime))
		result := <-done
		require.NoError(t, result.err)
		assert.Len(t, result.workers, 2)
		require.NoError(t, FinishWorkerReservation(ctx, runtime))
	})
}

func TestAcquirePoweredUpRefreshesFootprintWhileWaiting(t *testing.T) {
	for _, change := range []string{"suspend", "wake", "all suspended"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runtime := newReservationRuntime()
				runtime.authority.states["worker-0"] = "ALLOCATED"
				if change == "wake" {
					runtime.authority.states["worker-1"] = "IDLE+POWERED_DOWN"
				}
				ctx := WithWorkerReservation(t.Context(), NewReservationManager(), t.Name())
				selector := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator")
				done := make(chan workerSelectionResult, 1)
				go func() {
					workers, err := selector.AcquireAllPoweredUp(ctx, "")
					done <- workerSelectionResult{workers: workers, err: err}
				}()
				synctest.Wait()
				runtime.authority.mu.Lock()
				assert.Empty(t, runtime.authority.leases, "never acquire a partial footprint")
				runtime.authority.states["worker-0"] = "IDLE"
				runtime.authority.states["worker-1"] = "IDLE+POWERED_DOWN"
				if change == "wake" {
					runtime.authority.states["worker-1"] = "IDLE"
				} else if change == "all suspended" {
					runtime.authority.states["worker-0"] = "IDLE+POWERED_DOWN"
				}
				runtime.authority.mu.Unlock()
				result := <-done
				if change == "all suspended" {
					require.True(t, IsInsufficientWorkers(result.err))
					assert.Empty(t, runtime.authority.leases)
				} else {
					require.NoError(t, result.err)
					want := []string{"worker-0"}
					if change == "wake" {
						want = append(want, "worker-1")
					}
					assert.ElementsMatch(t, want, WorkerNames(result.workers))
				}
				require.NoError(t, FinishWorkerReservation(ctx, runtime))
			})
		})
	}
}

func gpuNodeSetRuntime(firstState string) *reservationRuntime {
	runtime := newReservationRuntime()
	runtime.authority.nodeSets = `{"items":[{"metadata":{"name":"gpu-a"},"spec":{"replicas":2,"gpu":{"enabled":true}}},{"metadata":{"name":"gpu-b"},"spec":{"replicas":2,"gpu":{"enabled":true}}}]}`
	runtime.authority.states = map[string]string{
		"gpu-a-0": firstState, "gpu-a-1": firstState,
		"gpu-b-0": "IDLE", "gpu-b-1": "IDLE",
	}
	return runtime
}

func TestAcquireSameNodeSetChoosesAvailablePair(t *testing.T) {
	for _, state := range []string{"ALLOCATED", "IDLE+POWERED_DOWN"} {
		t.Run(state, func(t *testing.T) {
			runtime := gpuNodeSetRuntime(state)
			ctx := WithWorkerReservation(t.Context(), NewReservationManager(), t.Name())
			selector := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator")
			workers, err := selector.Acquire(ctx, WorkerRequirements{Kind: "GPU", Count: 2, Idle: true, SameNodeSet: true})
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{"gpu-b-0", "gpu-b-1"}, WorkerNames(workers))
			require.NoError(t, FinishWorkerReservation(ctx, runtime))
		})
	}
}

func TestAcquireSameNodeSetReselectsWithoutCombiningPartialPairs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := gpuNodeSetRuntime("IDLE")
		runtime.authority.states["gpu-a-1"] = "ALLOCATED"
		runtime.authority.states["gpu-b-1"] = "ALLOCATED"
		ctx := WithWorkerReservation(t.Context(), NewReservationManager(), t.Name())
		selector := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator")
		done := make(chan workerSelectionResult, 1)
		go func() {
			workers, err := selector.Acquire(ctx, WorkerRequirements{Kind: "GPU", Count: 2, Idle: true, SameNodeSet: true})
			done <- workerSelectionResult{workers: workers, err: err}
		}()
		synctest.Wait()
		runtime.authority.mu.Lock()
		assert.Empty(t, runtime.authority.leases)
		runtime.authority.states["gpu-b-1"] = "IDLE"
		runtime.authority.mu.Unlock()
		result := <-done
		require.NoError(t, result.err)
		assert.ElementsMatch(t, []string{"gpu-b-0", "gpu-b-1"}, WorkerNames(result.workers))
		require.NoError(t, FinishWorkerReservation(ctx, runtime))
	})
}

func TestAcquireSameNodeSetSkipsOnlyUnconfiguredPair(t *testing.T) {
	runtime := gpuNodeSetRuntime("IDLE")
	delete(runtime.authority.states, "gpu-a-1")
	delete(runtime.authority.states, "gpu-b-1")
	runtime.authority.nodeSets = `{"items":[{"metadata":{"name":"gpu-a"},"spec":{"replicas":1,"gpu":{"enabled":true}}},{"metadata":{"name":"gpu-b"},"spec":{"replicas":1,"gpu":{"enabled":true}}}]}`
	ctx := WithWorkerReservation(t.Context(), NewReservationManager(), t.Name())
	selector := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator")
	_, err := selector.Acquire(ctx, WorkerRequirements{Kind: "GPU", Count: 2, SameNodeSet: true})
	require.True(t, IsInsufficientWorkers(err), "%v", err)
	assert.Empty(t, runtime.authority.leases)
	require.NoError(t, FinishWorkerReservation(ctx, runtime))
}

func TestAcquisitionTimeoutDoesNotReportParkedWorkersAsUnexpected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := newReservationRuntime()
		runtime.authority.states = map[string]string{
			"worker-manual-0": "IDLE+CLOUD",
			"worker-manual-1": "IDLE+CLOUD+POWERED_DOWN",
		}
		runtime.authority.nodeSets = `{"items":[{"metadata":{"name":"worker-manual"},"spec":{"replicas":2,"ephemeralNodes":true,"nodeConfig":{"autoResume":false}}}]}`
		owner := acquireNative(t, runtime, NewReservationManager(), "worker-manual-0")
		ctx := WithWorkerAcquireTimeout(t.Context(), 3*time.Second)
		ctx = WithWorkerReservation(ctx, NewReservationManager(), t.Name())
		_, err := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator").Acquire(ctx, WorkerRequirements{Count: 1})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Contains(t, err.Error(), "(2 configured, 2 discovered)")
		assert.Contains(t, err.Error(), "powered down without auto resume: worker-manual-1")
		assert.NotContains(t, err.Error(), "unexpected")
		require.NoError(t, FinishWorkerReservation(ctx, runtime))
		require.NoError(t, FinishWorkerReservation(owner, runtime))
	})
}
