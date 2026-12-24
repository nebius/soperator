package acceptance

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const testTargetSoperatorVersion = "5.0.0"

func TestRunnerRunsWithoutExpectedUbuntuVersion(t *testing.T) {
	const key = "E2E_EXPECTED_UBUNTU_VERSION"
	t.Setenv(key, "26.04") // Restore the caller's environment after Unsetenv.
	require.NoError(t, os.Unsetenv(key))
	_, present := os.LookupEnv(key)
	require.False(t, present)

	var passingRuns int
	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		Suites: []SuiteConfig{{
			Name:           "unset-ubuntu",
			Source:         testRunnableFeatureSource("features/sample.feature", "a passing step runs"),
			StepRegistrars: []StepRegistrar{testRunnableStepRegistrar(&passingRuns)},
		}},
	})
	require.NoError(t, err)
	require.NoError(t, runner.Run(t.Context()))
	require.Equal(t, 1, passingRuns)
}

func TestRunnerRejectsUnsupportedWorkloadUbuntuVersion(t *testing.T) {
	t.Setenv("E2E_EXPECTED_UBUNTU_VERSION", "22.04")
	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		Suites:                 []SuiteConfig{testSampleSuite()},
	})
	require.NoError(t, err)
	require.ErrorContains(t, runner.Run(t.Context()), `unsupported Ubuntu version "22.04"`)
}

func TestRunnerSuiteTagFilter(t *testing.T) {
	tests := []struct {
		name            string
		tags            string
		excludeUnstable bool
		excludeHeavy    bool
		excludeManual   bool
		want            string
	}{
		{
			name:            "default shared filters exclude unstable",
			excludeUnstable: true,
			excludeManual:   true,
			want:            "~@unstable && ~@manual",
		},
		{
			name: "no filters when filters are disabled",
			want: "",
		},
		{
			name:            "custom suite tags are combined with option-driven filters",
			tags:            "@smoke && ~@slow",
			excludeUnstable: true,
			excludeManual:   true,
			want:            "@smoke && ~@slow && ~@unstable && ~@manual",
		},
		{
			name:            "manual exclusion joins the other filters",
			excludeUnstable: true,
			excludeHeavy:    true,
			excludeManual:   true,
			want:            "~@unstable && ~@heavy && ~@manual",
		},
		{
			name:            "enabling manual scenarios keeps the other exclusions",
			tags:            "@smoke",
			excludeUnstable: true,
			excludeHeavy:    true,
			want:            "@smoke && ~@unstable && ~@heavy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			suite := testSampleSuite()
			suite.Tags = tt.tags
			suite.ExcludeUnstable = tt.excludeUnstable
			suite.ExcludeHeavy = tt.excludeHeavy
			suite.ExcludeManual = tt.excludeManual
			runner, err := NewRunner(RunnerConfig{
				KubectlContext:         "dev-context",
				TargetSoperatorVersion: testTargetSoperatorVersion,
				Suites:                 []SuiteConfig{suite},
			})
			require.NoError(t, err)
			assert.Equal(t, tt.want, runner.suiteTagFilter(runner.suites[0]))
		})
	}
}

func TestRunnerHeavyAndUnstableSelection(t *testing.T) {
	for _, tt := range []struct {
		name            string
		excludeHeavy    bool
		excludeUnstable bool
		excludeManual   bool
		paths           []string
		want            []string
	}{
		{name: "default", excludeHeavy: true, excludeUnstable: true, excludeManual: true, want: []string{"ordinary"}},
		{name: "full and periodic", excludeUnstable: true, excludeManual: true, want: []string{"ordinary", "heavy"}},
		{name: "unstable only", excludeHeavy: true, excludeManual: true, want: []string{"ordinary", "unstable"}},
		{name: "all", want: []string{"ordinary", "heavy", "unstable", "both", "manual", "manual heavy"}},
		{name: "selector respects heavy exclusion", excludeHeavy: true, excludeManual: true, paths: []string{"features/selection.feature:6"}},
		{name: "selector allows heavy when enabled", excludeUnstable: true, excludeManual: true, paths: []string{"features/selection.feature:6"}, want: []string{"heavy"}},
		{name: "selector respects manual exclusion", excludeHeavy: true, excludeUnstable: true, excludeManual: true, paths: []string{"features/selection.feature:15"}},
		{name: "selector runs manual when allowed", excludeHeavy: true, excludeUnstable: true, paths: []string{"features/selection.feature:15"}, want: []string{"manual"}},
		{name: "selector respects heavy exclusion on a manual heavy scenario", excludeHeavy: true, excludeUnstable: true, paths: []string{"features/selection.feature:18"}},
		{name: "selector runs manual heavy with heavy opt-in", excludeUnstable: true, paths: []string{"features/selection.feature:18"}, want: []string{"manual heavy"}},
		{name: "feature selector runs manual when allowed", excludeHeavy: true, excludeUnstable: true, want: []string{"ordinary", "manual"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var ran []string
			source := FeatureSource{
				FS: fstest.MapFS{"features/selection.feature": {Data: []byte(`Feature: Selection
  @soperator_version_>=5.0.0
  Scenario: ordinary
    Then the ordinary scenario runs
  @heavy @soperator_version_>=5.0.0
  Scenario: heavy
    Then the heavy scenario runs
  @unstable @soperator_version_>=5.0.0
  Scenario: unstable
    Then the unstable scenario runs
  @heavy @unstable @soperator_version_>=5.0.0
  Scenario: both
    Then the both scenario runs
  @manual @soperator_version_>=5.0.0
  Scenario: manual
    Then the manual scenario runs
  @manual @heavy @soperator_version_>=5.0.0
  Scenario: manual heavy
    Then the manual heavy scenario runs
  @soperator_version_>=6.0.0
  Scenario: future
    Then the future scenario runs
`)}},
				Paths: []string{"features/selection.feature"},
			}
			if len(tt.paths) > 0 {
				source.Paths = tt.paths
			}
			runner, err := NewRunner(RunnerConfig{
				KubectlContext: "dev-context", TargetSoperatorVersion: "5.0.0",
				Suites: []SuiteConfig{{
					Name: "selection", Source: source,
					VersionAxes:  []ScenarioVersionAxis{SoperatorVersionAxis("5.0.0")},
					ExcludeHeavy: tt.excludeHeavy, ExcludeUnstable: tt.excludeUnstable, ExcludeManual: tt.excludeManual,
					StepRegistrars: []StepRegistrar{func(sc *godog.ScenarioContext, _ *framework.ClusterInfo, _ framework.Runtime) {
						sc.Step(`^the (.+) scenario runs$`, func(name string) error {
							ran = append(ran, name)
							return nil
						})
					}},
				}},
			})
			require.NoError(t, err)
			require.NoError(t, runner.runConfiguredSuites(context.Background(), testClusterInfo(), nil, runner.suites))
			assert.Equal(t, tt.want, ran)
		})
	}
}

func TestRunnerSuiteFeaturePaths(t *testing.T) {
	source := testFeatureSource()

	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: "4.1.5-reb85d0e5",
		Suites: []SuiteConfig{
			{
				Name:        "sample",
				Source:      source,
				VersionAxes: []ScenarioVersionAxis{SoperatorVersionAxis("4.1.5-reb85d0e5")},
			},
		},
	})
	require.NoError(t, err)
	paths, err := runner.suiteFeaturePaths(&framework.ClusterInfo{TargetSoperatorVersion: "4.1.5"}, runner.suites[0])
	require.NoError(t, err)
	assert.Equal(t, []string{"features/sample.feature:3"}, paths)

	source.Paths = []string{"features/sample.feature:3", "features/sample.feature:7"}
	runner, err = NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		Suites: []SuiteConfig{
			{
				Name:        "sample",
				Source:      source,
				VersionAxes: []ScenarioVersionAxis{SoperatorVersionAxis(testTargetSoperatorVersion)},
			},
		},
	})
	require.NoError(t, err)
	paths, err = runner.suiteFeaturePaths(testClusterInfo(), runner.suites[0])
	require.NoError(t, err)
	assert.Equal(t, []string{"features/sample.feature:3", "features/sample.feature:7"}, paths)
}

func TestRunnerSuiteFeaturePathsAllowsUnversionedSuites(t *testing.T) {
	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		Suites: []SuiteConfig{
			{Name: "custom", Source: testFeatureSource()},
		},
	})
	require.NoError(t, err)

	paths, err := runner.suiteFeaturePaths(testClusterInfo(), runner.suites[0])
	require.NoError(t, err)
	assert.Equal(t, []string{"features/sample.feature"}, paths)
}

func TestNewRunnerSuiteValidation(t *testing.T) {
	tests := []struct {
		name   string
		suites []SuiteConfig
		want   string
	}{
		{
			name: "requires at least one suite",
			want: "at least one suite is required",
		},
		{
			name:   "requires suite name",
			suites: []SuiteConfig{{Source: testFeatureSource()}},
			want:   "suite name is required",
		},
		{
			name:   "requires filename-safe suite name",
			suites: []SuiteConfig{{Name: "sample suite", Source: testFeatureSource()}},
			want:   `suite name "sample suite" must match ^[A-Za-z0-9._-]+$`,
		},
		{
			name:   "rejects duplicate suite name",
			suites: []SuiteConfig{testSampleSuite(), testSampleSuite()},
			want:   `duplicate suite name "sample"`,
		},
		{
			name:   "requires source FS",
			suites: []SuiteConfig{{Name: "sample", Source: FeatureSource{Paths: []string{"features/sample.feature"}}}},
			want:   `suite "sample" source FS is required`,
		},
		{
			name:   "requires source paths",
			suites: []SuiteConfig{{Name: "sample", Source: FeatureSource{FS: fstest.MapFS{}}}},
			want:   `suite "sample" must include at least one feature path`,
		},
		{
			name: "rejects empty source path",
			suites: []SuiteConfig{
				{Name: "sample", Source: FeatureSource{FS: fstest.MapFS{}, Paths: []string{"features/sample.feature", " "}}},
			},
			want: `suite "sample" feature path cannot be empty`,
		},
		{
			name: "rejects nil step registrar",
			suites: []SuiteConfig{
				{
					Name:           "sample",
					Source:         testFeatureSource(),
					StepRegistrars: []StepRegistrar{nil},
				},
			},
			want: `suite "sample" step registrar 0 is nil`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewRunner(RunnerConfig{
				KubectlContext:         "dev-context",
				TargetSoperatorVersion: testTargetSoperatorVersion,
				Suites:                 tt.suites,
			})
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

func TestNewRunnerRequiresTargetSoperatorVersion(t *testing.T) {
	_, err := NewRunner(RunnerConfig{
		KubectlContext: "dev-context",
		Suites:         []SuiteConfig{testSampleSuite()},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "target Soperator version is required")
}

func TestNewRunnerDefaultsToSharedRuntime(t *testing.T) {
	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         " dev-context ",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		Suites:                 []SuiteConfig{testSampleSuite()},
	})
	require.NoError(t, err)
	require.IsType(t, &world{}, runner.runtime)
	runtime := runner.runtime.(*world)
	assert.Equal(t, "dev-context", runtime.kubectlContext)
	assert.Equal(t, defaultSlurmClusterName, runtime.slurmClusterName)
}

func TestRunnerUsesConfiguredRuntimeForScenarioCommands(t *testing.T) {
	var calls [][]string
	runtime := &runnerTestRuntime{
		Runtime: NewRuntime("dev-context", "soperator"),
		local: framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
			calls = append(calls, args)
			return "caller runtime", nil
		}),
	}
	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		Runtime:                runtime,
		Suites: []SuiteConfig{{
			Name:   "custom-runtime",
			Source: testRunnableFeatureSource("features/runtime.feature", "the caller runtime executes a command"),
			StepRegistrars: []StepRegistrar{func(sc *godog.ScenarioContext, _ *framework.ClusterInfo, runtime framework.Runtime) {
				sc.Step(`^the caller runtime executes a command$`, func(ctx context.Context) error {
					output, err := runtime.Local().Run(ctx, "nebius", "mk8s", "node-group", "get", "--id", "test-group")
					if err != nil {
						return err
					}
					assert.Equal(t, "caller runtime", output)
					return nil
				})
			}},
		}},
	})
	require.NoError(t, err)
	require.NoError(t, runner.Run(t.Context()))
	assert.Equal(t, [][]string{{"nebius", "mk8s", "node-group", "get", "--id", "test-group"}}, calls)
}

type runnerTestRuntime struct {
	framework.Runtime
	local framework.ArgsScope
}

func (r *runnerTestRuntime) Local() framework.ArgsScope {
	return r.local
}

func TestRunnerRunConfiguredSuitesRunsAllSuitesAndAggregatesFailures(t *testing.T) {
	var passingRuns int
	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		Suites: []SuiteConfig{
			{
				Name:           "failing",
				Source:         testRunnableFeatureSource("features/failing.feature", "a failing step runs"),
				StepRegistrars: []StepRegistrar{testRunnableStepRegistrar(&passingRuns)},
			},
			{
				Name:           "passing",
				Source:         testRunnableFeatureSource("features/passing.feature", "a passing step runs"),
				StepRegistrars: []StepRegistrar{testRunnableStepRegistrar(&passingRuns)},
			},
		},
	})
	require.NoError(t, err)

	err = runner.runConfiguredSuites(context.Background(), testClusterInfo(), nil, runner.suites)
	require.Error(t, err)
	assert.ErrorContains(t, err, `suite "failing": godog exited with status 1`)
	assert.Equal(t, 1, passingRuns)
}

func TestRunnerRunConfiguredSuitesSkipsEmptySuites(t *testing.T) {
	var passingRuns int
	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		Suites: []SuiteConfig{
			{
				Name:        "empty",
				Source:      testFeatureSource(),
				VersionAxes: []ScenarioVersionAxis{SoperatorVersionAxis("3.0.0")},
			},
			{
				Name:           "passing",
				Source:         testRunnableFeatureSource("features/passing.feature", "a passing step runs"),
				StepRegistrars: []StepRegistrar{testRunnableStepRegistrar(&passingRuns)},
			},
		},
	})
	require.NoError(t, err)

	require.NoError(t, runner.runConfiguredSuites(context.Background(), testClusterInfo(), nil, runner.suites))
	assert.Equal(t, 1, passingRuns)
}

func TestRunnerRunConfiguredSuitesErrorsWhenAllSuitesAreEmpty(t *testing.T) {
	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		Suites: []SuiteConfig{
			{
				Name:        "empty",
				Source:      testFeatureSource(),
				VersionAxes: []ScenarioVersionAxis{SoperatorVersionAxis("3.0.0")},
			},
		},
	})
	require.NoError(t, err)

	err = runner.runConfiguredSuites(context.Background(), testClusterInfo(), nil, runner.suites)
	require.Error(t, err)
	assert.ErrorContains(t, err, "no acceptance scenarios compatible with Soperator version 5.0.0")
}

func TestRunnerMakesScenarioArtifactPathsAvailableToSteps(t *testing.T) {
	outputDir := t.TempDir()
	var observed framework.ScenarioArtifactPaths
	runner, err := NewRunner(RunnerConfig{
		KubectlContext:         "dev-context",
		TargetSoperatorVersion: testTargetSoperatorVersion,
		OutputDir:              outputDir,
		Suites: []SuiteConfig{
			{
				Name:   "sample",
				Source: testRunnableFeatureSource("features/passing.feature", "scenario artifacts are available"),
				StepRegistrars: []StepRegistrar{
					func(sc *godog.ScenarioContext, _ *framework.ClusterInfo, _ framework.Runtime) {
						sc.Step(`^scenario artifacts are available$`, func(ctx context.Context) error {
							var ok bool
							observed, ok = framework.ScenarioArtifacts(ctx)
							if !ok {
								return errors.New("scenario artifacts are missing")
							}
							return nil
						})
					},
				},
			},
		},
	})
	require.NoError(t, err)

	require.NoError(t, runner.runConfiguredSuites(context.Background(), testClusterInfo(), nil, runner.suites))
	assert.True(t, strings.HasPrefix(observed.RunnerDir, outputDir+"/scenarios/sample/"))
	assert.True(t, strings.HasPrefix(observed.JailDir, framework.AcceptanceScenarioArtifactsDir+"/sample/"))
	_, err = os.Stat(observed.RunnerDir)
	require.NoError(t, err)
}

func testSampleSuite() SuiteConfig {
	return SuiteConfig{
		Name:        "sample",
		Source:      testFeatureSource(),
		VersionAxes: []ScenarioVersionAxis{SoperatorVersionAxis(testTargetSoperatorVersion)},
	}
}

func testFeatureSource() FeatureSource {
	return FeatureSource{
		FS: fstest.MapFS{
			"features/sample.feature": {Data: []byte(`Feature: Sample
  @soperator_version_>=4.0.0
  Scenario: old scenario
    Then old behavior works

  @soperator_version_>=5.0.0
  Scenario: new scenario
    Then new behavior works
`)},
		},
		Paths: []string{"features/sample.feature"},
	}
}

func testRunnableFeatureSource(path, step string) FeatureSource {
	return FeatureSource{
		FS: fstest.MapFS{
			path: {Data: []byte(`Feature: Runnable
  Scenario: runs
    Then ` + step + `
`)},
		},
		Paths: []string{path},
	}
}

func testRunnableStepRegistrar(passingRuns *int) StepRegistrar {
	return func(sc *godog.ScenarioContext, info *framework.ClusterInfo, runtime framework.Runtime) {
		sc.Step(`^a passing step runs$`, func() error {
			*passingRuns = *passingRuns + 1
			return nil
		})
		sc.Step(`^a failing step runs$`, func() error {
			return errors.New("expected failure")
		})
	}
}

func testClusterInfo() *framework.ClusterInfo {
	return &framework.ClusterInfo{
		TargetSoperatorVersion: testTargetSoperatorVersion,
	}
}
