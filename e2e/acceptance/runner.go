package acceptance

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cucumber/godog"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/reports"
	"github.com/nebius/soperator/e2e/acceptance/internal/sharedsteps"
	"github.com/nebius/soperator/e2e/acceptance/internal/versionfilter"
)

type timingCtxKey string

type reservationManagerContextKey struct{}

type scenarioErrorContextKey struct{}

type scenarioError struct{ err error }

const (
	scenarioStartTimeKey    timingCtxKey = "acceptance_scenario_start_time"
	stepStartTimeKey        timingCtxKey = "acceptance_step_start_time"
	defaultSlurmClusterName              = "soperator"
)

var suiteNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Runner executes a configured Godog acceptance suite against a Soperator cluster.
type Runner struct {
	suites                 []SuiteConfig
	slurmClusterName       string
	targetSoperatorVersion string
	outputDir              string
	runtime                framework.Runtime
	workerAcquireTimeout   time.Duration
	workerCleanupTimeout   time.Duration
	reservationOptions     framework.ReservationOptions
}

// RunnerConfig configures an acceptance suite run.
type RunnerConfig struct {
	KubectlContext         string
	SlurmClusterName       string
	TargetSoperatorVersion string
	OutputDir              string
	Suites                 []SuiteConfig
	WorkerAcquireTimeout   time.Duration
	WorkerCleanupTimeout   time.Duration
	ReservationOptions     framework.ReservationOptions
	// Runtime defaults to NewRuntime when nil.
	Runtime framework.Runtime
}

// NewRunner constructs an acceptance runner.
func NewRunner(config RunnerConfig) (*Runner, error) {
	if config.WorkerAcquireTimeout < 0 || config.WorkerCleanupTimeout < 0 {
		return nil, fmt.Errorf("validate worker reservation timeouts: must not be negative")
	}
	kubectlContext := strings.TrimSpace(config.KubectlContext)
	if kubectlContext == "" {
		return nil, fmt.Errorf("kubectl context is required")
	}

	slurmClusterName := strings.TrimSpace(config.SlurmClusterName)
	if slurmClusterName == "" {
		slurmClusterName = defaultSlurmClusterName
	}

	targetVersion := strings.TrimSpace(config.TargetSoperatorVersion)
	if targetVersion == "" {
		return nil, fmt.Errorf("target Soperator version is required")
	}
	normalizedTargetVersion, err := framework.NormalizeSoperatorVersion(targetVersion)
	if err != nil {
		return nil, fmt.Errorf("target Soperator version: %w", err)
	}
	suites, err := normalizeSuites(config.Suites)
	if err != nil {
		return nil, err
	}
	if len(suites) == 0 {
		return nil, fmt.Errorf("at least one suite is required")
	}
	runtime := config.Runtime
	if runtime == nil {
		runtime = NewRuntime(kubectlContext, slurmClusterName)
	}

	return &Runner{
		suites:                 suites,
		slurmClusterName:       slurmClusterName,
		targetSoperatorVersion: normalizedTargetVersion,
		outputDir:              strings.TrimSpace(config.OutputDir),
		runtime:                runtime,
		workerAcquireTimeout:   config.WorkerAcquireTimeout,
		workerCleanupTimeout:   config.WorkerCleanupTimeout,
		reservationOptions:     config.ReservationOptions,
	}, nil
}

// Run executes the configured acceptance suite.
func (r *Runner) Run(ctx context.Context) error {
	platform, err := sharedsteps.ResolvePlatformVersions(r.targetSoperatorVersion, os.Getenv("E2E_EXPECTED_UBUNTU_VERSION"))
	if err != nil {
		return err
	}
	ctx, err = sharedsteps.WithWorkloadImages(ctx, platform)
	if err != nil {
		return err
	}
	info := &framework.ClusterInfo{
		SlurmClusterName:       r.slurmClusterName,
		TargetSoperatorVersion: r.targetSoperatorVersion,
		ExpectedUbuntuVersion:  platform.Ubuntu,
		ExpectedCUDAVersion:    platform.CUDA,
	}

	return r.runConfiguredSuites(ctx, info, r.runtime, r.suites)
}

func (r *Runner) runConfiguredSuites(ctx context.Context, info *framework.ClusterInfo, runtime framework.Runtime, suites []SuiteConfig) (result error) {
	ctx = framework.WithLoginCoordination(ctx)
	world, _ := runtime.(*world)
	var commands *commandPod
	defer func() {
		if commands != nil {
			result = errors.Join(result, commands.cleanup(ctx))
		}
		if world != nil {
			world.commands = nil
		}
	}()
	for _, suite := range suites {
		if suite.WorkerReservations {
			ctx = context.WithValue(ctx, reservationManagerContextKey{}, framework.NewReservationManager())
			break
		}
	}
	selectedSuites := 0
	var failures []error
	for _, suite := range suites {
		features, err := r.suiteFeaturePaths(info, suite)
		if err != nil {
			failures = append(failures, fmt.Errorf("select suite %q scenarios: %w", suite.Name, err))
			continue
		}
		if len(features) == 0 {
			log.Printf("acceptance: suite %s selected no scenarios", suite.Name)
			continue
		}
		selectedSuites++
		selected, err := (godog.TestSuite{Options: &godog.Options{
			FS: suite.Source.FS, Paths: features, Tags: r.suiteTagFilter(suite),
		}}).RetrieveFeatures()
		if err != nil {
			failures = append(failures, fmt.Errorf("filter suite %q scenarios: %w", suite.Name, err))
			continue
		}
		var hasScenarios bool
		for _, feature := range selected {
			hasScenarios = hasScenarios || len(feature.Pickles) > 0
		}
		if !hasScenarios {
			continue
		}
		if world != nil {
			world.commands = nil
			if suite.StableCommands {
				if commands == nil {
					commands = &commandPod{runtime: world, cluster: r.slurmClusterName}
				}
				world.commands = commands
				if _, err := commands.ensure(ctx); err != nil {
					failures = append(failures, fmt.Errorf("suite %q command endpoint: %w", suite.Name, err))
					continue
				}
			}
		}
		suiteRuntime := runtime
		if runtime != nil {
			suiteRuntime = loginRuntime{Runtime: runtime, stableCommands: world != nil && suite.StableCommands}
		}
		if err := r.runSuite(ctx, info, suiteRuntime, suite, features); err != nil {
			failures = append(failures, err)
		}
	}
	if selectedSuites == 0 && len(failures) == 0 {
		failures = append(failures, fmt.Errorf("no acceptance scenarios compatible with Soperator version %s", info.TargetSoperatorVersion))
	}

	return errors.Join(failures...)
}

func (r *Runner) suiteTagFilter(suite SuiteConfig) string {
	var filters []string

	if suite.ExcludeUnstable {
		log.Printf("acceptance: suite %s excluding @unstable scenarios", suite.Name)
		filters = append(filters, "~@unstable")
	}
	if suite.ExcludeHeavy {
		log.Printf("acceptance: suite %s excluding @heavy scenarios", suite.Name)
		filters = append(filters, "~@heavy")
	}
	if suite.ExcludeManual {
		log.Printf("acceptance: suite %s excluding @manual scenarios", suite.Name)
		filters = append(filters, "~@manual")
	}

	return combineTags(suite.Tags, strings.Join(filters, " && "))
}

func normalizeSuites(suites []SuiteConfig) ([]SuiteConfig, error) {
	if len(suites) == 0 {
		return nil, nil
	}

	out := make([]SuiteConfig, 0, len(suites))
	seen := make(map[string]struct{}, len(suites))
	for _, suite := range suites {
		if suite.Concurrency < 0 {
			return nil, fmt.Errorf("suite %q concurrency must not be negative", suite.Name)
		}
		if suite.Concurrency == 0 {
			suite.Concurrency = 1
		}
		name := strings.TrimSpace(suite.Name)
		if name == "" {
			return nil, fmt.Errorf("suite name is required")
		}
		if !suiteNamePattern.MatchString(name) {
			return nil, fmt.Errorf("suite name %q must match %s", name, suiteNamePattern.String())
		}
		if _, ok := seen[name]; ok {
			return nil, fmt.Errorf("duplicate suite name %q", name)
		}
		seen[name] = struct{}{}

		if suite.Source.FS == nil {
			return nil, fmt.Errorf("suite %q source FS is required", name)
		}
		paths := slices.Clone(suite.Source.Paths)
		if len(paths) == 0 {
			return nil, fmt.Errorf("suite %q must include at least one feature path", name)
		}
		for i, path := range paths {
			paths[i] = strings.TrimSpace(path)
			if paths[i] == "" {
				return nil, fmt.Errorf("suite %q feature path cannot be empty", name)
			}
		}
		registrars := slices.Clone(suite.StepRegistrars)
		for i, registrar := range registrars {
			if registrar == nil {
				return nil, fmt.Errorf("suite %q step registrar %d is nil", name, i)
			}
		}

		out = append(out, SuiteConfig{
			Name: name,
			Source: FeatureSource{
				FS:    suite.Source.FS,
				Paths: paths,
			},
			VersionAxes:        slices.Clone(suite.VersionAxes),
			Tags:               strings.TrimSpace(suite.Tags),
			StepRegistrars:     registrars,
			ExcludeUnstable:    suite.ExcludeUnstable,
			ExcludeHeavy:       suite.ExcludeHeavy,
			ExcludeManual:      suite.ExcludeManual,
			Concurrency:        suite.Concurrency,
			WorkerReservations: suite.WorkerReservations,
			StableCommands:     suite.StableCommands,
		})
	}
	return out, nil
}

func (r *Runner) suiteFeaturePaths(info *framework.ClusterInfo, suite SuiteConfig) ([]string, error) {
	paths := slices.Clone(suite.Source.Paths)
	if len(suite.VersionAxes) > 0 {
		var err error
		axes := make([]versionfilter.Axis, 0, len(suite.VersionAxes))
		for _, axis := range suite.VersionAxes {
			axes = append(axes, axis.versionFilterAxis())
		}
		paths, err = versionfilter.SelectScenarios(
			versionfilter.FeatureSource{FS: suite.Source.FS, Paths: suite.Source.Paths},
			axes...,
		)
		if err != nil {
			return nil, err
		}
	}
	log.Printf("acceptance: target Soperator version=%s", info.TargetSoperatorVersion)
	log.Printf("acceptance: suite %s running scenarios: %s", suite.Name, strings.Join(paths, ", "))
	return paths, nil
}

func (r *Runner) runSuite(ctx context.Context, info *framework.ClusterInfo, runtime framework.Runtime, suite SuiteConfig, features []string) error {
	if suite.WorkerReservations && ctx.Value(reservationManagerContextKey{}) == nil {
		ctx = context.WithValue(ctx, reservationManagerContextKey{}, framework.NewReservationManager())
	}
	format, err := reports.Format(r.outputDir, suite.Name)
	if err != nil {
		return fmt.Errorf("suite %q report format: %w", suite.Name, err)
	}

	var jail framework.CommandScope
	if runtime != nil {
		jail = runtime.Jail()
	}
	artifactsManager := framework.NewArtifactsManager(r.outputDir, jail)
	var teamCityReporter *reports.TeamCityReporter
	if reports.TeamCityEnabled() {
		teamCityReporter = reports.NewTeamCityReporter(os.Stdout)
	}
	tags := r.suiteTagFilter(suite)
	cleanup := reports.NewCleanupFailures()
	godogSuite := godog.TestSuite{
		Name: suite.Name,
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			sc.Before(func(ctx context.Context, scenario *godog.Scenario) (context.Context, error) {
				cleanup.Register(scenario)
				return ctx, nil
			})
			r.initializeSuiteScenario(sc, info, runtime, suite, artifactsManager, teamCityReporter, cleanup.Record)
		},
		Options: &godog.Options{
			Concurrency:    suite.Concurrency,
			Format:         format,
			FS:             suite.Source.FS,
			Paths:          features,
			TestingT:       nil,
			Strict:         true,
			DefaultContext: ctx,
			Tags:           tags,
		},
	}

	suiteStart := time.Now()
	log.Printf("acceptance: suite %s started concurrency=%d worker_reservations=%t", suite.Name, suite.Concurrency, suite.WorkerReservations)
	status := godogSuite.Run()
	log.Printf("acceptance: suite %s finished duration=%s", suite.Name, time.Since(suiteStart).Round(time.Millisecond))
	var runErr error
	if status != 0 {
		runErr = fmt.Errorf("suite %q: godog exited with status %d", suite.Name, status)
	}
	return errors.Join(cleanup.Err(), runErr, cleanup.PromoteReports(r.outputDir, suite.Name))
}

func (r *Runner) initializeSuiteScenario(
	sc *godog.ScenarioContext,
	info *framework.ClusterInfo,
	runtime framework.Runtime,
	suite SuiteConfig,
	artifactsManager *framework.ArtifactsManager,
	teamCityReporter *reports.TeamCityReporter,
	recordCleanupFailure func(string, error),
) {
	sc.Before(func(ctx context.Context, scenario *godog.Scenario) (context.Context, error) {
		ctx = framework.WithScenarioLoginAccess(ctx)
		ctx = framework.WithReservationOptions(ctx, r.reservationOptions)
		ctx = framework.WithWorkerAcquireTimeout(ctx, r.workerAcquireTimeout)
		ctx = framework.WithWorkerCleanupTimeout(ctx, r.workerCleanupTimeout)
		if suite.WorkerReservations {
			manager := ctx.Value(reservationManagerContextKey{}).(*framework.ReservationManager)
			return framework.WithWorkerReservation(ctx, manager, suite.Name+"/"+scenario.Id+"/"+scenario.Name), nil
		}
		return framework.WithWorkerCleanup(ctx), nil
	})
	if teamCityReporter != nil {
		registerTeamCityStateHook(sc, suite.Name)
	}
	registerScenarioArtifacts(sc, suite.Name, runtime, artifactsManager)
	registerSkipHook(sc)
	sc.After(func(ctx context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		return context.WithValue(ctx, scenarioErrorContextKey{}, scenarioError{err: err}), nil
	})
	for _, register := range suite.StepRegistrars {
		register(sc, info, runtime)
	}
	sc.After(func(ctx context.Context, scenario *godog.Scenario, scenarioErr error) (context.Context, error) {
		defer framework.FinishLoginAccess(ctx)
		original, _ := ctx.Value(scenarioErrorContextKey{}).(scenarioError)
		cleanupErr := nonSkipError(cleanupHookError(scenarioErr, original.err))
		framework.RecordWorkerCleanupError(ctx, cleanupErr)
		err := framework.FinishWorkerReservation(ctx, runtime)
		if err == nil && errors.Is(scenarioErr, godog.ErrSkip) {
			err = nonSkipError(scenarioErr)
		}
		if err != nil {
			// Godog can classify a joined skip and cleanup failure as a skip.
			// Preserve cleanup failure independently in the suite result.
			recordCleanupFailure(scenario.Id, fmt.Errorf("scenario %q cleanup: %w", scenario.Name, err))
			recordTeamCityScenarioFailure(ctx, errors.Join(scenarioErr, err))
		}
		return ctx, err
	})
	registerTimingHooks(sc)
	if teamCityReporter != nil {
		registerTeamCityResultHooks(sc, teamCityReporter)
	}
}

// Godog joins each hook error on the left of the accumulated error. Remove the
// original step failure from the right branch so a cleanup returning the same
// sentinel (for example context.Canceled) is still recorded as a cleanup failure.
func cleanupHookError(err, original error) error {
	if err == nil || errors.Is(original, err) {
		return nil
	}
	if original == nil {
		return err
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		failures := slices.Clone(wrapped.Unwrap())
		if len(failures) > 0 {
			last := len(failures) - 1
			failures[last] = cleanupHookError(failures[last], original)
		}
		return errors.Join(failures...)
	case interface{ Unwrap() error }:
		return cleanupHookError(wrapped.Unwrap(), original)
	default:
		return err
	}
}

// nonSkipError removes ErrSkip from joined failures while preserving
// the context of other errors. A chain that only wraps ErrSkip is a clean skip.
func nonSkipError(err error) error {
	if !errors.Is(err, godog.ErrSkip) {
		return err
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		var failures []error
		for _, inner := range wrapped.Unwrap() {
			failures = append(failures, nonSkipError(inner))
		}
		return errors.Join(failures...)
	case interface{ Unwrap() error }:
		return nonSkipError(wrapped.Unwrap())
	default:
		return nil
	}
}

func registerScenarioArtifacts(
	sc *godog.ScenarioContext,
	suiteName string,
	runtime framework.Runtime,
	manager *framework.ArtifactsManager,
) {
	sc.Before(func(ctx context.Context, scenario *godog.Scenario) (context.Context, error) {
		preparedCtx, err := manager.PrepareScenario(ctx, suiteName, scenario.Uri, scenario.Name, scenario.Id)
		if err != nil {
			if runtime != nil {
				runtime.Logf("Prepare artifacts for scenario %q: %v", scenario.Name, err)
			} else {
				log.Printf("acceptance: prepare artifacts for scenario %q: %v", scenario.Name, err)
			}
		}
		return preparedCtx, nil
	})
}

func registerSkipHook(sc *godog.ScenarioContext) {
	sc.Before(func(ctx context.Context, scenario *godog.Scenario) (context.Context, error) {
		for _, t := range scenario.Tags {
			if t.Name == "@skip" {
				log.Printf("acceptance: scenario %q has @skip, marking as skipped", scenario.Name)
				return ctx, godog.ErrSkip
			}
		}
		return ctx, nil
	})
}

func registerTimingHooks(sc *godog.ScenarioContext) {
	sc.Before(func(ctx context.Context, scenario *godog.Scenario) (context.Context, error) {
		log.Printf("acceptance: scenario started: %q", scenario.Name)
		return context.WithValue(ctx, scenarioStartTimeKey, time.Now()), nil
	})

	sc.StepContext().Before(func(ctx context.Context, step *godog.Step) (context.Context, error) {
		return context.WithValue(ctx, stepStartTimeKey, time.Now()), nil
	})

	sc.StepContext().After(func(ctx context.Context, step *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		duration := "unknown"
		if startedAt, ok := ctx.Value(stepStartTimeKey).(time.Time); ok && !startedAt.IsZero() {
			duration = time.Since(startedAt).Round(time.Millisecond).String()
		}
		if err != nil {
			log.Printf("acceptance: step finished: %q status=%s duration=%s err=%v", step.Text, status, duration, err)
			return ctx, nil
		}
		log.Printf("acceptance: step finished: %q status=%s duration=%s", step.Text, status, duration)
		return ctx, nil
	})

	sc.After(func(ctx context.Context, scenario *godog.Scenario, err error) (context.Context, error) {
		duration := "unknown"
		if startedAt, ok := ctx.Value(scenarioStartTimeKey).(time.Time); ok && !startedAt.IsZero() {
			duration = time.Since(startedAt).Round(time.Millisecond).String()
		}
		if err != nil {
			log.Printf("acceptance: scenario finished: %q duration=%s err=%v", scenario.Name, duration, err)
			return ctx, nil
		}
		log.Printf("acceptance: scenario finished: %q duration=%s", scenario.Name, duration)
		return ctx, nil
	})
}

func newWorld(kubectlContext, slurmClusterName string) *world {
	return &world{
		logPrefix:        "acceptance",
		kubectlContext:   kubectlContext,
		slurmClusterName: slurmClusterName,
	}
}

// NewRuntime constructs the shared acceptance runtime.
func NewRuntime(kubectlContext, slurmClusterName string) framework.Runtime {
	slurmClusterName = strings.TrimSpace(slurmClusterName)
	if slurmClusterName == "" {
		slurmClusterName = defaultSlurmClusterName
	}
	return newWorld(strings.TrimSpace(kubectlContext), slurmClusterName)
}

func (w *world) logf(format string, args ...any) {
	log.Printf("%s: %s", w.logPrefix, fmt.Sprintf(format, args...))
}
