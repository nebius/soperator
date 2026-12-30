package acceptance

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

type fallbackLoginTestRuntime struct {
	framework.Runtime
	calls int
}

func (r *fallbackLoginTestRuntime) scope() framework.CommandScope {
	return framework.NewCommandScope(func(context.Context, string) (string, error) {
		r.calls++
		return "executed on a real login", nil
	})
}
func (r *fallbackLoginTestRuntime) Jail() framework.CommandScope       { return r.scope() }
func (r *fallbackLoginTestRuntime) Controller() framework.CommandScope { return r.scope() }
func (r *fallbackLoginTestRuntime) Worker(framework.WorkerInfo) framework.CommandScope {
	return r.scope()
}
func (r *fallbackLoginTestRuntime) WorkerPod(framework.WorkerPodInfo) framework.CommandScope {
	return r.scope()
}

func TestRunnerCoordinatesFallbackLoginCommands(t *testing.T) {
	for _, test := range []struct {
		name   string
		custom bool
		stable bool
	}{
		{"direct built-in concurrency", false, false},
		{"custom direct concurrency", true, false},
		{"custom ConcurrentSuites endpoint fallback", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := stubKubectl(t, "echo executed\n")
			world := &world{slurmClusterName: "soperator", loginPodName: "login-0", controllerPodName: "controller-0"}
			custom := &fallbackLoginTestRuntime{Runtime: world}
			var runtime framework.Runtime = world
			if test.custom {
				runtime = custom
			}
			suite := SuiteConfig{Name: "fallback", Concurrency: 8, StableCommands: test.stable,
				Source: testRunnableFeatureSource("features/fallback.feature", "login commands coordinate"),
				StepRegistrars: []StepRegistrar{func(sc *godog.ScenarioContext, _ *framework.ClusterInfo, runtime framework.Runtime) {
					sc.Step(`^login commands coordinate$`, func(ctx context.Context) error {
						mutation := framework.WithScenarioLoginAccess(ctx)
						if err := framework.AcquireLoginMutation(mutation); err != nil {
							return err
						}
						defer framework.FinishLoginAccess(mutation)
						for _, scope := range []framework.CommandScope{runtime.Jail(), runtime.Controller(),
							runtime.Worker(framework.WorkerInfo{Name: "worker-0"}), runtime.WorkerPod(framework.WorkerPodInfo{PodName: "worker-0"})} {
							commandCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
							_, err := scope.Run(commandCtx, "hostname")
							cancel()
							if !errors.Is(err, context.DeadlineExceeded) {
								return fmt.Errorf("real-login command bypassed active mutation: %v", err)
							}
						}
						return nil
					})
				}}}
			runner, err := NewRunner(RunnerConfig{KubectlContext: "unused", TargetSoperatorVersion: "5.0.0", Runtime: runtime, Suites: []SuiteConfig{suite}})
			require.NoError(t, err)
			require.NoError(t, runner.Run(t.Context()))
			require.Zero(t, custom.calls)
			require.NoFileExists(t, calls)
		})
	}
}
