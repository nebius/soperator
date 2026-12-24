package sharedsteps

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

type vmLeaseRuntime struct {
	*workloadRuntime
	local        framework.ArgsScope
	fresh        bool
	freshWorkers map[string]bool
}

func (r *vmLeaseRuntime) Local() framework.ArgsScope { return r.local }
func (r *vmLeaseRuntime) WaitFor(ctx context.Context, description string, timeout, interval time.Duration, condition func(context.Context) (bool, error)) error {
	return (&computeInstanceRuntime{}).WaitFor(ctx, description, timeout, interval, condition)
}

func newVMLeaseSteps(t *testing.T) (*VMStopStart, *vmLeaseRuntime) {
	t.Helper()
	base, selector := newWorkloadRuntime(t)
	r := &vmLeaseRuntime{workloadRuntime: base}
	controller, kubectl := base.controller, base.kubectl
	base.controller = framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
		if command == "scontrol show topoconf" {
			require.NotEmpty(t, r.lease, "capture topology only after native acquisition")
			return "- topology: flat\n  flat: true\n", nil
		}
		output, err := controller.Run(ctx, command)
		if strings.HasPrefix(command, "scontrol -o show node ") {
			for _, name := range []string{"worker-0", "worker-1"} {
				stamp := "2026-12-10T10:00:00"
				if r.fresh && name == "worker-0" || r.freshWorkers[name] {
					stamp = "2026-12-10T11:00:00"
				}
				output = strings.ReplaceAll(output, "NodeName="+name+" ", "NodeName="+name+" InstanceId=instance-"+name+" SlurmdStartTime="+stamp+" ")
			}
		}
		return output, err
	})
	base.kubectl = framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
		if args[1] == "node" {
			return `{"metadata":{"name":"host","uid":"host-uid"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`, nil
		}
		return kubectl.Run(ctx, args...)
	})
	return NewVMStopStart(r, framework.NewSlurmClient(r), framework.NewKubectlClient(r), selector), r
}

func TestVMStopStartUsesOneSharedLeaseAndBoundRecoveryJobs(t *testing.T) {
	s, r := newVMLeaseSteps(t)
	ctx := withDisruptiveReservation(t.Context(), t.Name())
	require.Same(t, ctx, withDisruptiveReservation(ctx, "borrow runner scope"))
	require.NoError(t, s.reserveWorkers(ctx, 2))
	assert.Equal(t, "worker-0,worker-1", r.nodes)
	assert.Equal(t, "instance-worker-0", s.workers[0].SlurmNode.InstanceID)
	_, err := s.runCheckJob(ctx, s.workerNames(), "true", "--gpus-per-node=8")
	require.NoError(t, err)
	assert.Equal(t, 1, r.acquisitions)
	log := strings.Join(r.log, "\n")
	assert.Contains(t, log, "Flags=STATIC_ALLOC")
	assert.Contains(t, log, "--reservation="+r.lease)
	assert.Contains(t, log, "--gpus-per-node=8")
	assert.NotContains(t, log, "IGNORE_JOBS")
	require.NoError(t, framework.FinishWorkerReservation(ctx, r))
	assert.True(t, r.deleted)
}

func TestVMStopStartRejectsUnownedHostSiblingBeforeComputeRequest(t *testing.T) {
	s, r := newVMLeaseSteps(t)
	ctx := withDisruptiveReservation(t.Context(), t.Name())
	require.NoError(t, s.reserveWorkers(ctx, 1))
	r.local = framework.NewArgsScope(func(context.Context, ...string) (string, error) {
		t.Fatal("an unowned sibling must prevent the Compute mutation")
		return "", nil
	})
	require.ErrorContains(t, s.stopVMs(ctx), "outside the scenario reservation")
	assert.False(t, s.workersDisrupted)
	require.NoError(t, framework.FinishWorkerReservation(ctx, r))
}

func TestVMStopStartCancellationReleasesLeaseAndReportsCleanupFailure(t *testing.T) {
	for _, mode := range []string{"known operation", "lost operation ID", "known start operation", "lost start operation ID", "pending stop", "failed restart", "stale registration", "failed drain restoration"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, r := newVMLeaseSteps(t)
				ctx, cancel := context.WithCancel(withDisruptiveReservation(t.Context(), t.Name()))
				defer cancel()
				require.NoError(t, s.reserveWorkers(ctx, 2))
				starting := strings.Contains(mode, "start operation")
				stopped := starting
				if starting {
					s.workersDisrupted = true
					s.stoppedInstances = map[string]bool{"instance-worker-0": true}
				}
				if mode == "failed drain restoration" {
					s.drainedWorker = "worker-0"
					controller := r.controller
					r.controller = framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
						if command == "scontrol show node 'worker-0'" {
							return "NodeName=worker-0 State=IDLE+DRAIN Reason=" + vmStopStartDrainReason, nil
						}
						if strings.HasPrefix(command, "scontrol update nodename=") {
							return "", errors.New("restore drain refused")
						}
						return controller.Run(ctx, command)
					})
				}
				r.local = framework.NewArgsScope(func(callCtx context.Context, args ...string) (string, error) {
					switch args[3] {
					case "stop":
						stopped = true
						cancel() // The request was accepted; its response was lost.
						if mode == "lost operation ID" {
							return "", context.Canceled
						}
						return `{"id":"op-stop"}`, context.Canceled
					case "operation":
						require.NoError(t, callCtx.Err(), "restoration must survive scenario cancellation")
						if mode == "pending stop" {
							return `{"id":"op-stop"}`, nil
						}
						return fmt.Sprintf(`{"id":%q,"finished_at":"2026-12-10T11:00:00Z"}`, args[6]), nil
					case "start":
						if mode == "failed restart" {
							return "", errors.New("restart unavailable")
						}
						stopped = false
						r.fresh = mode != "stale registration"
						if starting {
							cancel()
							if mode == "lost start operation ID" {
								return "", context.Canceled
							}
							return `{"id":"op-start"}`, context.Canceled
						}
						return `{"id":"op-start"}`, nil
					case "get":
						state := "RUNNING"
						if args[5] == "instance-worker-0" && stopped {
							state = "STOPPED"
						}
						return fmt.Sprintf(`{"status":{"state":%q}}`, state), nil
					}
					return "", fmt.Errorf("unexpected Compute call %v", args)
				})
				var actionErr error
				if starting {
					actionErr = s.startVMs(ctx)
				} else {
					actionErr = s.stopVMs(ctx)
				}
				require.ErrorIs(t, actionErr, context.Canceled)
				s.CleanupAndReset(ctx)
				err := framework.FinishWorkerReservation(ctx, r)
				if mode == "known operation" || mode == "known start operation" {
					require.NoError(t, err)
				} else {
					require.Error(t, err)
					if mode == "failed drain restoration" {
						assert.ErrorContains(t, err, "restore drain refused")
					}
				}
				assert.True(t, r.deleted)
				assert.Empty(t, s.workers)
			})
		})
	}
}

func TestRolloutReservesCompleteNodeSetAndRefreshesBaseline(t *testing.T) {
	s, r := rolloutSelectionTestSteps(rolloutSelectionTestNodeSet("worker", 3))
	ctx := withDisruptiveReservation(t.Context(), t.Name())
	r.afterKubeRead = func(args ...string) {
		if args[1] == "nodeset" && r.lease != "" {
			for i := range r.podsByNodeSet["worker"] {
				r.podsByNodeSet["worker"][i].UID = "fresh-pod-uid"
			}
		}
	}
	require.NoError(t, s.prepareRolloutWorkers(ctx))
	assert.Equal(t, "worker-0,worker-1,worker-2", r.reservedNodes)
	assert.EqualValues(t, "fresh-pod-uid", s.initialPods["worker-2"].UID)
	require.Len(t, r.submissions, 2)
	for _, command := range r.submissions {
		assert.Contains(t, command, "--reservation="+r.lease)
	}
	require.NoError(t, framework.FinishWorkerReservation(ctx, r))
}

func TestRestartCleanupRequiresFreshRegistrationAfterCancellation(t *testing.T) {
	for _, recovered := range []bool{false, true} {
		t.Run(fmt.Sprintf("recovered=%t", recovered), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				baseline := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
				reads := 0
				r := healthCheckReplacementRuntime{
					kubectl: framework.NewArgsScope(func(ctx context.Context, _ ...string) (string, error) {
						require.NotErrorIs(t, ctx.Err(), context.Canceled)
						return `{"metadata":{"name":"worker-0","uid":"new-pod"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}`, nil
					}),
					controller: framework.NewCommandScope(func(context.Context, string) (string, error) {
						reads++
						started := baseline
						if recovered && reads > 1 {
							started = baseline.Add(time.Minute)
						}
						return "NodeName=worker-0 State=IDLE SlurmdStartTime=" + started.Format("2006-01-02T15:04:05"), nil
					}),
				}
				s := NewSystemChecks(r, framework.NewSlurmClient(r), framework.NewKubectlClient(r), nil)
				s.worker = framework.WorkerInfo{Name: "worker-0", SlurmNode: framework.SlurmNodeInfo{SlurmdStartTime: baseline}}
				s.workerPod.Name, s.workerPod.UID, s.restartedWorkerPodUID = "worker-0", "old-pod", "old-pod"
				ctx, cancel := context.WithCancel(framework.WithWorkerCleanup(t.Context()))
				cancel()
				s.CleanupAndReset(ctx)
				err := framework.FinishWorkerReservation(ctx, r)
				if recovered {
					require.NoError(t, err)
					assert.Equal(t, 2, reads, "a Ready new Pod alone must not end recovery")
				} else {
					require.ErrorContains(t, err, "fresh slurmd registration")
				}
				assert.Empty(t, s.restartedWorkerPodUID)
			})
		})
	}
}

func TestVMStopStartRestoresCapturedInstancesAfterPodLoss(t *testing.T) {
	for _, phase := range []string{"start step", "cleanup"} {
		for _, placement := range []string{"evicted", "moved"} {
			t.Run(phase+"/"+placement, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, r := newVMLeaseSteps(t)
					ctx, cancel := context.WithCancel(withDisruptiveReservation(t.Context(), t.Name()))
					defer cancel()
					require.NoError(t, s.reserveWorkers(ctx, 2))
					r.freshWorkers = make(map[string]bool)
					stopped := make(map[string]bool)
					disrupted := false
					var starts []string
					kubectl := r.kubectl
					r.kubectl = framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
						if disrupted && len(starts) < 2 && placement == "evicted" && args[1] == "pods" {
							return `{"items":[]}`, nil
						}
						output, err := kubectl.Run(ctx, args...)
						if disrupted && placement == "moved" {
							output = strings.ReplaceAll(output, `"nodeName":"host"`, `"nodeName":"new-host"`)
							output = strings.ReplaceAll(output, `"name":"host"`, `"name":"new-host"`)
						}
						return output, err
					})
					r.local = framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
						require.NoError(t, ctx.Err())
						id := args[5]
						switch args[3] {
						case "stop":
							disrupted, stopped[id] = true, true
						case "start":
							starts = append(starts, id)
							stopped[id] = false
							r.freshWorkers[strings.TrimPrefix(id, "instance-")] = true
						case "operation":
							return fmt.Sprintf(`{"id":%q,"finished_at":"2026-12-10T11:00:00Z"}`, args[6]), nil
						case "get":
							state := instanceStateRunning
							if stopped[id] {
								state = instanceStateStopped
							}
							return fmt.Sprintf(`{"status":{"state":%q}}`, state), nil
						}
						return fmt.Sprintf(`{"id":%q}`, "op-"+args[3]+"-"+id), nil
					})
					require.NoError(t, s.stopVMs(ctx))
					if phase == "start step" {
						require.NoError(t, s.startVMs(ctx))
					}
					cancel()
					s.CleanupAndReset(ctx)
					assert.Equal(t, []string{"instance-worker-0", "instance-worker-1"}, starts)
					require.NoError(t, framework.FinishWorkerReservation(ctx, r))
					assert.True(t, r.deleted)
				})
			})
		}
	}
}

func TestVMStopStartFailedStopDistinguishesUnchangedAndDisruptedWorkers(t *testing.T) {
	for _, tc := range []struct {
		name, stopped string
		fresh         bool
	}{
		{name: "rejected stops"},
		{name: "mixed outcomes", stopped: "worker-1", fresh: true},
		{name: "failed stop with side effects", stopped: "worker-0", fresh: true},
		{name: "failed stop needs fresh registration", stopped: "worker-0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, r := newVMLeaseSteps(t)
				ctx, cancel := context.WithCancel(withDisruptiveReservation(t.Context(), t.Name()))
				defer cancel()
				require.NoError(t, s.reserveWorkers(ctx, 2))
				r.freshWorkers = make(map[string]bool)
				var starts []string
				r.local = framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
					require.NoError(t, ctx.Err())
					id := args[5]
					switch args[3] {
					case "operation":
						operation := args[6]
						code := 0
						if strings.HasPrefix(operation, "op-stop-") && !(tc.name == "mixed outcomes" && operation == "op-stop-instance-worker-1") {
							code = 9
						}
						return fmt.Sprintf(`{"id":%q,"finished_at":"2026-12-10T11:00:00Z","status":{"code":%d,"message":"stop rejected"}}`, operation, code), nil
					case "get":
						state := instanceStateRunning
						if id == "instance-"+tc.stopped && len(starts) == 0 {
							state = instanceStateStopped
						}
						return fmt.Sprintf(`{"status":{"state":%q}}`, state), nil
					case "start":
						starts = append(starts, id)
						r.freshWorkers[tc.stopped] = tc.fresh
					}
					return fmt.Sprintf(`{"id":%q}`, "op-"+args[3]+"-"+id), nil
				})
				scenarioErr := s.stopVMs(ctx)
				require.ErrorContains(t, scenarioErr, "failed with code 9")
				cancel()
				s.CleanupAndReset(ctx)
				err := framework.FinishWorkerReservation(ctx, r)
				if tc.stopped != "" && !tc.fresh {
					require.ErrorContains(t, err, "fresh slurmd registration")
				} else {
					require.NoError(t, err)
				}
				assert.True(t, r.deleted)
				if tc.stopped == "" {
					assert.Empty(t, starts)
				} else {
					assert.Equal(t, []string{"instance-" + tc.stopped}, starts)
				}
			})
		})
	}
}

func TestRolloutAcquiresAnyCompleteNodeSetWithCPUPreference(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy []string
		want string
	}{
		{name: "CPU before alphabetically first GPU", want: "b-cpu"},
		{name: "second CPU when first is busy", busy: []string{"b-cpu-0"}, want: "c-cpu"},
		{name: "GPU when CPU sets cannot fit", busy: []string{"b-cpu-0", "c-cpu-0"}, want: "a-gpu"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gpu := rolloutSelectionTestNodeSet("a-gpu", 2)
			cpu := rolloutSelectionTestNodeSet("b-cpu", 2)
			cpu.Spec.GPU.Enabled = false
			otherCPU := rolloutSelectionTestNodeSet("c-cpu", 3)
			otherCPU.Spec.GPU.Enabled = false
			s, r := rolloutSelectionTestSteps(gpu, cpu, otherCPU)
			r.states = make(map[string]string)
			for _, name := range tc.busy {
				r.states[name] = "ALLOCATED"
			}
			ctx := withDisruptiveReservation(t.Context(), t.Name())
			require.NoError(t, s.prepareRolloutWorkers(ctx))
			assert.Equal(t, tc.want, s.nodeSet.Metadata.Name)
			assert.ElementsMatch(t, s.workerNames, strings.Split(r.reservedNodes, ","))
			assert.Len(t, s.initialPods, len(s.workerNames))
			for _, command := range r.submissions {
				assert.Contains(t, command, "--reservation="+r.lease)
				assert.Contains(t, command, "--nodelist='"+tc.want+"-")
			}
			require.NoError(t, framework.FinishWorkerReservation(ctx, r))
		})
	}
}

func TestRolloutRejectsMembershipOrBudgetChangesAfterAcquisition(t *testing.T) {
	for _, change := range []string{"membership", "budget"} {
		t.Run(change, func(t *testing.T) {
			s, r := rolloutSelectionTestSteps(rolloutSelectionTestNodeSet("worker", 2))
			r.afterKubeRead = func(args ...string) {
				if r.lease != "" && args[1] == "pods" {
					if change == "membership" {
						r.nodeSets[0].Spec.Replicas = 3
					} else {
						r.nodeSets[0].Spec.MaxUnavailable = new(intstr.FromInt(1))
					}
				}
			}
			ctx := withDisruptiveReservation(t.Context(), t.Name())
			err := s.prepareRolloutWorkers(ctx)
			require.Error(t, err)
			assert.NotErrorIs(t, err, godog.ErrSkip)
			assert.Empty(t, r.submissions)
			if change == "membership" {
				assert.ErrorContains(t, err, "active workers changed during acquisition")
			} else {
				assert.ErrorContains(t, err, "rollout budget")
			}
			require.NoError(t, framework.FinishWorkerReservation(ctx, r))
		})
	}
}
