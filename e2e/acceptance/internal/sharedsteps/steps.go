package sharedsteps

import (
	"context"
	"fmt"

	"github.com/cucumber/godog"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

type scenarioScopedStepFamily interface {
	RegisterSteps(sc *godog.ScenarioContext)
	// CleanupAndReset runs before and after every scenario that uses the shared
	// step registrar. It must be cheap when the family has no tracked state.
	CleanupAndReset(ctx context.Context)
}

// RegisterAll registers every shared Soperator step family.
func RegisterAll(sc *godog.ScenarioContext, info *framework.ClusterInfo, runtime framework.Runtime) {
	slurm := framework.NewSlurmClient(runtime)
	kubectl := framework.NewKubectlClient(runtime)
	selector := framework.NewWorkerSelector(kubectl, slurm, info.SlurmClusterName)
	for _, family := range []scenarioScopedStepFamily{
		NewClusterCreation(info, runtime, kubectl, selector),
		NewAccounting(info, runtime, slurm, kubectl, selector),
		NewSlurmConfig(info, slurm),
		NewSlurmConfigUpdates(info, runtime, slurm, kubectl),
		NewLoginAutoscaling(info, runtime, kubectl),
		NewLoginUpdates(info, runtime, kubectl),
		NewLoginUserIsolation(info, runtime, kubectl),
		NewMemoryIsolation(info, runtime, slurm, kubectl, selector),
		NewTailscale(info, runtime, kubectl),
		NewObservability(kubectl, runtime, info.SlurmClusterName, selector),
		NewInternalSSH(runtime, selector),
		NewSSSD(info, runtime, slurm, kubectl, selector),
		NewPAMSlurmAdopt(info, runtime, slurm, kubectl, selector),
		NewPackageInstallation(runtime, selector),
		NewGPUProfiling(runtime, slurm, selector),
		NewNCCL(runtime, selector),
		NewNCCLDebug(runtime, slurm, kubectl, selector),
		NewNCCLDebugStress(runtime, slurm, kubectl, selector),
		NewSystemSettings(info, runtime, slurm, kubectl, selector),
		NewNVIDIALibraries(runtime, slurm, kubectl, selector),
		NewTaskPrologEnv(runtime, selector),
		NewSoperatorUtils(runtime, selector),
		NewFilesystemLayout(info, runtime, kubectl, selector),
		NewNodeSetEphemeralModeTransition(info, runtime, kubectl),
		NewStaticWorkerPowerDown(info, runtime, slurm, kubectl, selector),
		NewEphemeralManualPower(info, runtime, slurm, kubectl, selector),
		NewEphemeralAutoPower(info, runtime, slurm, kubectl),
		NewNodeReplacement(runtime, slurm, selector),
		NewWorkerRollingUpdate(info, runtime, slurm, kubectl, selector),
		NewDockerContainers(info, runtime, slurm, kubectl, selector),
		NewEnrootContainers(info, runtime, slurm, kubectl, selector),
		NewPassiveChecks(info, runtime, slurm, selector),
		NewJobTmpfs(info, runtime, slurm, kubectl, selector),
		NewLocalNVMe(runtime, kubectl, selector),
		NewActiveChecks(info, runtime, slurm, kubectl, selector),
		NewSystemChecks(runtime, slurm, kubectl, selector),
		NewTopology(info, runtime, kubectl, selector),
		NewTopologyLegacy(runtime, selector),
		NewTrainingBenchmark(runtime, selector),
		NewPerformance(runtime),
		NewVMStopStart(runtime, slurm, kubectl, selector),
		NewInfraNodeLoss(info, runtime, slurm, kubectl, selector),
		NewStuckJobRecovery(runtime, slurm, kubectl, selector),
	} {
		registerScenarioScoped(sc, family)
	}
}

func registerScenarioScoped(sc *godog.ScenarioContext, family scenarioScopedStepFamily) {
	sc.Before(func(ctx context.Context, scenario *godog.Scenario) (context.Context, error) {
		return ctx, cleanupStepFamily(ctx, family)
	})
	sc.After(func(ctx context.Context, scenario *godog.Scenario, err error) (context.Context, error) {
		return ctx, cleanupStepFamily(ctx, family)
	})
	family.RegisterSteps(sc)
}

func cleanupStepFamily(ctx context.Context, family scenarioScopedStepFamily) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("clean up %T: %v", family, recovered)
		}
	}()
	family.CleanupAndReset(context.WithoutCancel(ctx))
	return nil
}
