package framework

import (
	"context"
	"errors"
	"fmt"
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

func rolloutAlternativesRuntime() *reservationRuntime {
	runtime := newReservationRuntime()
	runtime.authority.nodeSets = `{"items":[{"metadata":{"name":"cpu-a"},"spec":{"replicas":2}},{"metadata":{"name":"cpu-b"},"spec":{"replicas":3}},{"metadata":{"name":"gpu"},"spec":{"replicas":2,"gpu":{"enabled":true}}}]}`
	runtime.authority.states = map[string]string{
		"cpu-a-0": "IDLE", "cpu-a-1": "IDLE",
		"cpu-b-0": "IDLE", "cpu-b-1": "IDLE", "cpu-b-2": "IDLE",
		"gpu-0": "IDLE", "gpu-1": "IDLE",
	}
	return runtime
}

func rolloutAlternatives(context.Context) ([]WorkerRequirements, error) {
	return []WorkerRequirements{
		{NodeSet: "cpu-a", Names: []string{"cpu-a-0", "cpu-a-1"}, Count: 2, Idle: true},
		{NodeSet: "cpu-b", Names: []string{"cpu-b-0", "cpu-b-1", "cpu-b-2"}, Count: 3, Idle: true},
		{NodeSet: "gpu", Names: []string{"gpu-0", "gpu-1"}, Count: 2, Idle: true},
	}, nil
}

func TestAcquireAnySelectsAnAvailableCompleteAlternative(t *testing.T) {
	for _, tc := range []struct {
		name        string
		busy        []string
		held        []string
		unsupported string
		want        []string
	}{
		{name: "CPU preference", want: []string{"cpu-a-0", "cpu-a-1"}},
		{name: "another complete CPU set", busy: []string{"cpu-a-0"}, want: []string{"cpu-b-0", "cpu-b-1", "cpu-b-2"}},
		{name: "GPU fallback without waiting", busy: []string{"cpu-a-0", "cpu-b-0"}, want: []string{"gpu-0", "gpu-1"}},
		{name: "another reservation owns CPU", held: []string{"cpu-a-0", "cpu-a-1"}, want: []string{"cpu-b-0", "cpu-b-1", "cpu-b-2"}},
		{name: "unsupported CPU topology", unsupported: "cpu-a", want: []string{"cpu-b-0", "cpu-b-1", "cpu-b-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := rolloutAlternativesRuntime()
			if len(tc.held) > 0 {
				owner := acquireNative(t, runtime, NewReservationManager(), tc.held...)
				t.Cleanup(func() { require.NoError(t, FinishWorkerReservation(owner, runtime)) })
			}
			for _, name := range tc.busy {
				runtime.authority.states[name] = "ALLOCATED"
			}
			ctx := WithWorkerReservation(t.Context(), NewReservationManager(), t.Name())
			selector := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator")
			workers, err := selector.AcquireAny(ctx, rolloutAlternatives, func(_ context.Context, needs WorkerRequirements) (bool, error) {
				for _, name := range needs.Names {
					assert.NotContains(t, tc.busy, name, "do not probe another scenario's unavailable workers")
					assert.NotContains(t, tc.held, name)
				}
				return needs.NodeSet != tc.unsupported, nil
			})
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.want, WorkerNames(workers))
			require.NoError(t, FinishWorkerReservation(ctx, runtime))
		})
	}
}

func TestAcquireAnyRefreshesAlternativesWithoutPartialReservations(t *testing.T) {
	for _, cancelWait := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelWait), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runtime := rolloutAlternativesRuntime()
				for _, name := range []string{"cpu-a-1", "cpu-b-1", "gpu-1"} {
					runtime.authority.states[name] = "ALLOCATED"
				}
				ctx, cancel := context.WithCancel(WithWorkerReservation(t.Context(), NewReservationManager(), t.Name()))
				defer cancel()
				selector := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator")
				done := make(chan workerSelectionResult, 1)
				var sparse bool
				go func() {
					workers, err := selector.AcquireAny(ctx, func(ctx context.Context) ([]WorkerRequirements, error) {
						choices, err := rolloutAlternatives(ctx)
						runtime.authority.mu.Lock()
						if sparse {
							choices[0].Names = []string{"cpu-a-0", "cpu-a-2"}
						}
						runtime.authority.mu.Unlock()
						return choices, err
					}, nil)
					done <- workerSelectionResult{workers: workers, err: err}
				}()
				synctest.Wait()
				runtime.authority.mu.Lock()
				assert.Empty(t, runtime.authority.leases, "free workers in different NodeSets must not form a partial allocation")
				if !cancelWait {
					sparse = true
					runtime.authority.states["cpu-a-2"] = "IDLE"
				}
				runtime.authority.mu.Unlock()
				if cancelWait {
					cancel()
				}
				result := <-done
				if cancelWait {
					require.ErrorIs(t, result.err, context.Canceled)
					assert.Empty(t, runtime.authority.leases)
				} else {
					require.NoError(t, result.err)
					assert.ElementsMatch(t, []string{"cpu-a-0", "cpu-a-2"}, WorkerNames(result.workers))
				}
				require.NoError(t, FinishWorkerReservation(ctx, runtime))
			})
		})
	}
}

func TestAcquireAnyDoesNotHideEligibilityErrors(t *testing.T) {
	runtime := rolloutAlternativesRuntime()
	ctx := WithWorkerReservation(t.Context(), NewReservationManager(), t.Name())
	selector := NewWorkerSelector(NewKubectlClient(runtime), NewSlurmClient(runtime), "soperator")
	_, err := selector.AcquireAny(ctx, rolloutAlternatives, func(context.Context, WorkerRequirements) (bool, error) {
		return false, errors.New("provider state is unreadable")
	})
	require.ErrorContains(t, err, "provider state is unreadable")
	assert.Empty(t, runtime.authority.leases)
	require.NoError(t, FinishWorkerReservation(ctx, runtime))
}
