package sharedsteps

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func newPassiveReservationSteps(t *testing.T) (*PassiveChecks, *workloadRuntime) {
	t.Helper()
	runtime, selector := newWorkloadRuntime(t)
	var mu sync.Mutex
	controller := runtime.controller
	runtime.controller = framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		out, err := controller.Run(ctx, command)
		return strings.ReplaceAll(out, "Gres=gpu:test:8", "Gres=gpu:test:8 CfgTRES=cpu=8,gres/gpu=8"), err
	})
	for _, name := range []string{"worker-0", "worker-1", "gpu-0"} {
		runtime.workers[name] = framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			require.NotEmpty(t, runtime.lease, "read clocks and reports only after acquiring the complete footprint")
			runtime.log = append(runtime.log, name+": "+command)
			if command == "date -u +%s" {
				return fmt.Sprint(periodicTestNotBefore.Unix()), nil
			}
			return periodicGPUReport(t, periodicGPUReportOptions{worker: name, runID: "baseline-" + name, status: "PASS", timestamp: periodicTestNotBefore}), nil
		})
	}
	return NewPassiveChecks(&framework.ClusterInfo{TargetSoperatorVersion: "5.0.0"}, runtime, framework.NewSlurmClient(runtime), selector), runtime
}

func TestPassivePeriodicAcquiresAllNodeSetsBeforeBaselines(t *testing.T) {
	for _, version := range []string{"5.0.0", "5.1.0"} {
		t.Run(version, func(t *testing.T) {
			steps, runtime := newPassiveReservationSteps(t)
			steps.info.TargetSoperatorVersion = version
			controller, kubectl := runtime.controller, runtime.kubectl
			runtime.controller = framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
				out, err := controller.Run(ctx, command)
				return strings.ReplaceAll(out, "worker-1", "gpu-0"), err
			})
			runtime.kubectl = framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
				if args[1] == "nodesets" {
					return `{"items":[{"metadata":{"name":"worker"},"spec":{"replicas":1,"gpu":{"enabled":true}}},{"metadata":{"name":"gpu"},"spec":{"replicas":1,"gpu":{"enabled":true}}}]}`, nil
				}
				out, err := kubectl.Run(ctx, args...)
				return strings.ReplaceAll(out, "worker-1", "gpu-0"), err
			})
			ctx := framework.WithWorkerReservation(t.Context(), framework.NewReservationManager(), t.Name())
			selected, err := steps.withWorkerReservation(steps.thePoweredUpGPUWorkersAreSelectedForPeriodicHealthChecks)(ctx)
			require.NoError(t, err)
			require.Same(t, ctx, selected, "borrow the runner's ownership scope")
			assert.Equal(t, 1, runtime.acquisitions)
			assert.ElementsMatch(t, []string{"gpu-0", "worker-0"}, strings.Split(runtime.nodes, ","))
			assert.ElementsMatch(t, []string{"gpu-0", "worker-0"}, steps.periodicGPUWorkerNames())
			assert.Empty(t, commandsContaining(runtime.log, "hc_program.sh"), "wait for automatic checks without invoking them")
			steps.CleanupAndReset(ctx)
			assert.NotEmpty(t, runtime.lease, "retain ownership through scenario cleanup")
			require.NoError(t, framework.FinishWorkerReservation(ctx, runtime))
			assert.True(t, runtime.deleted)
		})
	}
}

func TestPassivePeriodicFootprintPrerequisites(t *testing.T) {
	for _, state := range []string{"IDLE+POWERED_DOWN", "DOWN", "IDLE"} {
		t.Run(state, func(t *testing.T) {
			steps, runtime := newPassiveReservationSteps(t)
			base := runtime.controller
			runtime.controller = framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
				out, err := base.Run(ctx, command)
				return strings.ReplaceAll(out, "NodeName=worker-1 State=IDLE", "NodeName=worker-1 State="+state), err
			})
			ctx := framework.WithWorkerAcquireTimeout(t.Context(), 10*time.Millisecond)
			ctx, err := steps.withWorkerReservation(steps.thePoweredUpGPUWorkersAreSelectedForPeriodicHealthChecks)(ctx)
			if state == "DOWN" {
				require.ErrorContains(t, err, "state=DOWN")
				require.NotErrorIs(t, err, context.DeadlineExceeded, "report an unowned health failure promptly")
				assert.Empty(t, steps.periodicGPUChecks)
				assert.Empty(t, runtime.lease, "never acquire a partial footprint")
			} else {
				require.NoError(t, err)
				if state == "IDLE+POWERED_DOWN" {
					assert.Equal(t, []string{"worker-0"}, steps.periodicGPUWorkerNames())
				} else {
					assert.Len(t, steps.periodicGPUChecks, 2)
				}
			}
			require.NoError(t, framework.FinishWorkerReservation(ctx, runtime))
		})
	}
	steps, runtime := newPassiveReservationSteps(t)
	base := runtime.kubectl
	runtime.kubectl = framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
		out, err := base.Run(ctx, args...)
		if args[1] == "nodesets" {
			out = strings.ReplaceAll(out, `"enabled":true`, `"enabled":false`)
		}
		return out, err
	})
	ctx, err := steps.withWorkerReservation(steps.thePoweredUpGPUWorkersAreSelectedForPeriodicHealthChecks)(t.Context())
	require.ErrorIs(t, err, godog.ErrSkip)
	assert.Empty(t, runtime.lease)
	require.NoError(t, framework.FinishWorkerReservation(ctx, runtime))
}

func TestPassivePeriodicBlocksManualChecksAndGPUFaultsUntilRelease(t *testing.T) {
	for _, gpu := range []bool{false, true} {
		t.Run(fmt.Sprintf("GPU=%t", gpu), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				steps, runtime := newPassiveReservationSteps(t)
				ctx, err := steps.withWorkerReservation(steps.thePoweredUpGPUWorkersAreSelectedForPeriodicHealthChecks)(t.Context())
				require.NoError(t, err)
				other := NewPassiveChecks(steps.info, runtime, steps.slurm, steps.selector)
				selectWorker := other.aWorkerIsSelected
				if gpu {
					selectWorker = other.aGPUWorkerIsSelected
				}
				type result struct {
					ctx context.Context
					err error
				}
				done := make(chan result, 1)
				go func() {
					selected, err := other.withWorkerReservation(selectWorker)(t.Context())
					done <- result{ctx: selected, err: err}
				}()
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("another passive scenario acquired a GPU worker during periodic observation")
				default:
				}
				require.NoError(t, framework.FinishWorkerReservation(ctx, runtime))
				selected := <-done
				require.NoError(t, selected.err)
				assert.Equal(t, 2, runtime.acquisitions)
				called := false
				runtime.workerPod = framework.NewCommandScope(func(context.Context, string) (string, error) {
					require.NotEmpty(t, runtime.lease)
					called = true
					return "", nil
				})
				require.NoError(t, other.healthCheckProgramRunsOnTheSelectedWorker(selected.ctx))
				assert.True(t, called)
				require.NoError(t, framework.FinishWorkerReservation(selected.ctx, runtime))
			})
		})
	}
}

func TestPassivePeriodicBaselineFailureReleasesOwnership(t *testing.T) {
	steps, runtime := newPassiveReservationSteps(t)
	runtime.workers["worker-0"] = framework.NewCommandScope(func(context.Context, string) (string, error) {
		return "invalid-clock", nil
	})
	ctx, err := steps.withWorkerReservation(steps.thePoweredUpGPUWorkersAreSelectedForPeriodicHealthChecks)(t.Context())
	require.ErrorContains(t, err, "parse Unix time")
	require.NotEmpty(t, runtime.lease)
	steps.CleanupAndReset(ctx)
	require.NoError(t, framework.FinishWorkerReservation(ctx, runtime))
	assert.True(t, runtime.deleted)
}

func TestPassiveFaultCleanupFailureRetainsOwnership(t *testing.T) {
	steps, runtime := newPassiveReservationSteps(t)
	ctx, err := steps.withWorkerReservation(steps.aWorkerIsSelected)(t.Context())
	require.NoError(t, err)
	steps.allocMemScenarioActive = true
	runtime.workers[steps.worker.Name] = framework.NewCommandScope(func(context.Context, string) (string, error) {
		return "", errors.New("pressure file remains")
	})
	runtime.workerPod = framework.NewCommandScope(func(context.Context, string) (string, error) { return "", nil })
	controller := runtime.controller
	runtime.controller = framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
		if strings.HasPrefix(command, "scontrol show node ") {
			return "NodeName=worker-0 State=IDLE CPUAlloc=0", nil
		}
		return controller.Run(ctx, command)
	})
	steps.CleanupAndReset(ctx)
	require.ErrorContains(t, framework.FinishWorkerReservation(ctx, runtime), "pressure file remains")
	assert.False(t, runtime.deleted)
	assert.NotEmpty(t, runtime.lease)
}

func TestPassiveFaultSubmissionsCarryReservation(t *testing.T) {
	for _, version := range []string{"4.1.0", "5.0.0", "5.1.0"} {
		t.Run(version, func(t *testing.T) {
			steps, runtime := newPassiveReservationSteps(t)
			steps.info.TargetSoperatorVersion = version
			selectWorker := steps.aWorkerIsSelected
			submit := steps.anAllMemorySlurmJobIsSubmittedToTheSelectedWorker
			flag := "--mem=0"
			if version != "4.1.0" {
				selectWorker = steps.aGPUWorkerIsSelected
				submit = steps.aFullNodeGPUSlurmJobIsSubmittedToTheSelectedGPUWorker
				steps.gpuCount = 8
				flag = "--gpus-per-node=8"
			}
			ctx, err := steps.withWorkerReservation(selectWorker)(t.Context())
			require.NoError(t, err)
			var submission string
			base := runtime.jail
			runtime.jail = framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
				if strings.Contains(command, "sbatch ") {
					submission = command
				}
				if strings.HasPrefix(command, "sacct ") {
					return "42|FAILED|1:0|Prolog|2026-12-10T10:00:00|2026-12-10T10:00:05", nil
				}
				return base.Run(ctx, command)
			})
			require.NoError(t, submit(ctx))
			for _, required := range []string{"--reservation=" + runtime.lease, "--time=", "--no-requeue", flag} {
				assert.Contains(t, submission, required)
			}
			steps.CleanupAndReset(ctx)
			require.NoError(t, framework.FinishWorkerReservation(ctx, runtime))
			assert.True(t, runtime.deleted)
		})
	}
}

func TestPassiveMultiNodeFinalizerDrainsAfterLostResponseOrLongEpilog(t *testing.T) {
	for _, lostResponse := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost-response=%t", lostResponse), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				steps, runtime := newPassiveReservationSteps(t)
				ctx, err := steps.withWorkerReservation(steps.twoIdleGPUWorkersAreSelected)(t.Context())
				require.NoError(t, err)
				assert.Equal(t, 1, runtime.acquisitions)
				assert.Equal(t, "worker-0,worker-1", runtime.nodes)
				base := runtime.jail
				runtime.jail = framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
					if strings.Contains(command, "sbatch ") {
						assert.Contains(t, command, "--reservation="+runtime.lease)
						if lostResponse {
							return "", errors.New("submission response lost")
						}
					}
					if strings.HasPrefix(command, "sacct ") {
						return "42|COMPLETED|0:0|None|2026-12-10T10:00:00|2026-12-10T10:00:05", nil
					}
					return base.Run(ctx, command)
				})
				err = steps.aSlurmJobUsingEveryGPUOnBothWorkersRuns(ctx)
				if lostResponse {
					require.Error(t, err)
					assert.True(t, steps.multiNodeGPUJob.IsZero())
				} else {
					require.NoError(t, err)
				}
				runtime.drainUntil = time.Now().Add(7 * time.Minute)
				steps.CleanupAndReset(ctx)
				assert.Empty(t, commandsContaining(runtime.log, "jail: scancel"))
				require.NoError(t, framework.FinishWorkerReservation(ctx, runtime))
				assert.False(t, time.Now().Before(runtime.drainUntil))
				assert.True(t, runtime.deleted)
			})
		})
	}
}
