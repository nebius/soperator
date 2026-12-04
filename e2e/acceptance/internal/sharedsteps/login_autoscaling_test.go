package sharedsteps

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

func TestValidateLoginAutoscalingConfig(t *testing.T) {
	type fixture struct {
		enabled                   bool
		size, min, max, targetCPU int32
		raw                       string
	}
	for _, tc := range []struct {
		name   string
		change func(*fixture)
	}{
		{"enabled", nil},
		{"missing", func(f *fixture) { f.raw = "null" }},
		{"disabled", func(f *fixture) { f.enabled = false }},
		{"wrong minimum", func(f *fixture) { f.min++ }},
		{"wrong maximum", func(f *fixture) { f.max++ }},
		{"unexpected CPU target", func(f *fixture) { f.targetCPU++ }},
		{"wrong fixed size", func(f *fixture) { f.size++ }},
		{"malformed", func(f *fixture) { f.raw = "{" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture{
				enabled: true, size: loginAutoscalingInitialSize,
				min: loginAutoscalingInitialSize, max: loginAutoscalingMaxReplicas,
				targetCPU: loginAutoscalingTargetCPU,
			}
			if tc.change != nil {
				tc.change(&f)
			}
			config := fmt.Sprintf(
				`{"enabled":%t,"minReplicas":%d,"maxReplicas":%d,"targetCPUUtilizationPercentage":%d}`,
				f.enabled, f.min, f.max, f.targetCPU)
			if f.raw != "" {
				config = f.raw
			}
			var cluster kubeobjects.SlurmCluster
			cluster.Spec.SlurmNodes.Login.Size = f.size
			cluster.Spec.SlurmNodes.Login.Autoscaling = jsontext.Value(config)
			steps := LoginAutoscaling{initialSize: loginAutoscalingInitialSize, maxReplicas: loginAutoscalingMaxReplicas}
			err := steps.validateLoginAutoscalingConfig(cluster, steps.initialSize, true)
			if tc.change != nil {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestValidateLoginAutoscalingConfigUsesScenarioBounds(t *testing.T) {
	steps := LoginAutoscaling{initialSize: 4, maxReplicas: 6}
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			var cluster kubeobjects.SlurmCluster
			cluster.Spec.SlurmNodes.Login.Size = 1
			cluster.Spec.SlurmNodes.Login.Autoscaling = jsontext.Value(fmt.Sprintf(
				`{"enabled":%t,"minReplicas":%d,"maxReplicas":%d,"targetCPUUtilizationPercentage":%d}`,
				enabled, steps.initialSize, steps.maxReplicas, loginAutoscalingTargetCPU))
			require.NoError(t, steps.validateLoginAutoscalingConfig(cluster, 1, enabled))

			wrongMinimum := steps.initialSize + 1
			cluster.Spec.SlurmNodes.Login.Autoscaling = jsontext.Value(fmt.Sprintf(
				`{"enabled":%t,"minReplicas":%d,"maxReplicas":%d,"targetCPUUtilizationPercentage":%d}`,
				enabled, wrongMinimum, steps.maxReplicas, loginAutoscalingTargetCPU))
			err := steps.validateLoginAutoscalingConfig(cluster, 1, enabled)
			require.ErrorContains(t, err, fmt.Sprintf(`"minReplicas":%d`, wrongMinimum))
			assert.ErrorContains(t, err, fmt.Sprintf("expected size=1 enabled=%t min=%d max=%d CPU=%d",
				enabled, steps.initialSize, steps.maxReplicas, loginAutoscalingTargetCPU))
		})
	}
}

func TestLoginHelmReleaseReadyRequiresCurrentGeneration(t *testing.T) {
	var release loginHelmRelease
	release.Metadata = metav1.ObjectMeta{Name: "test", Generation: 4}
	require.Error(t, loginHelmReleaseReady(release))
	release.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, ObservedGeneration: 3}}
	require.ErrorContains(t, loginHelmReleaseReady(release), "generation=4")
	release.Status.Conditions[0].ObservedGeneration = 4
	require.NoError(t, loginHelmReleaseReady(release))
	release.Spec.Suspend = true
	require.ErrorContains(t, loginHelmReleaseReady(release), "suspended=true")
}

func TestRestoreLoginHelmValues(t *testing.T) {
	for _, originalJSON := range []string{
		`{}`,
		`{"slurmCluster":null}`,
		`{"slurmCluster":{"overrideValues":{"slurmNodes":{"login":{"size":null,"autoscaling":{"enabled":null,"maxReplicas":3}}}}}}`,
		`{"slurmCluster":{"overrideValues":{"slurmNodes":{"login":{"size":2,"autoscaling":{"enabled":true,"maxReplicas":3}}}}}}`,
	} {
		t.Run(originalJSON, func(t *testing.T) {
			var original, current map[string]any
			require.NoError(t, json.Unmarshal([]byte(originalJSON), &original))
			require.NoError(t, json.Unmarshal([]byte(originalJSON), &current))
			path := []string{"slurmCluster", "overrideValues", "slurmNodes", "login"}
			sizePath := append(slices.Clone(path), "size")
			enabledPath := append(slices.Clone(path), "autoscaling", "enabled")
			setLoginHelmValue(current, sizePath, 1)
			setLoginHelmValue(current, enabledPath, false)
			current["unrelated"] = "concurrent change"
			restoreLoginHelmValue(current, original, sizePath)
			restoreLoginHelmValue(current, original, enabledPath)
			assert.Equal(t, "concurrent change", current["unrelated"])
			delete(current, "unrelated")
			assert.Equal(t, original, current)
		})
	}
}

// Only execute the update poll; reconciliation and workload behavior belong to E2E.
type loginHelmFailureRuntime struct {
	framework.Runtime
	kube    framework.ArgsScope
	waitErr error
	waits   int
	logs    []string
}

func (r *loginHelmFailureRuntime) Kubectl() framework.ArgsScope { return r.kube }

func (r *loginHelmFailureRuntime) WaitFor(ctx context.Context, _ string, _, _ time.Duration, condition func(context.Context) (bool, error)) error {
	r.waits++
	var err error
	for range 3 {
		var ready bool
		ready, err = condition(ctx)
		if ready && err == nil {
			return r.waitErr
		}
	}
	return err
}

func (r *loginHelmFailureRuntime) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func TestLoginAutoscalingSkipsUnsupportedConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, parent, cluster, wantLog string
	}{
		{
			name:    "missing parent HelmRelease",
			wantLog: "HelmRelease " + clusterCreationHelmNamespace + "/" + loginAutoscalingParentRelease + " is absent",
		},
		{
			name:   "mismatched settings",
			parent: `{}`,
			cluster: fmt.Sprintf(`{"spec":{"slurmNodes":{"login":{"size":%d,"autoscaling":{"enabled":false,"minReplicas":%d,"maxReplicas":%d,"targetCPUUtilizationPercentage":%d}}}}}`,
				loginAutoscalingInitialSize, loginAutoscalingInitialSize, loginAutoscalingMaxReplicas+1, loginAutoscalingTargetCPU),
			wantLog: "SlurmCluster " + framework.SoperatorNamespace + "/soperator",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &loginHelmFailureRuntime{}
			runtime.kube = framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
				require.Equal(t, "get", args[0], "unsupported configuration must not mutate the cluster")
				switch args[1] {
				case "helmreleases.helm.toolkit.fluxcd.io":
					return tc.parent, nil
				case "slurmcluster":
					return tc.cluster, nil
				default:
					t.Fatalf("unexpected command: %v", args)
					return "", nil
				}
			})
			steps := NewLoginAutoscaling(&framework.ClusterInfo{SlurmClusterName: "soperator"}, runtime, framework.NewKubectlClient(runtime))

			err := steps.selectReadyLoginWorkload(t.Context())

			require.ErrorIs(t, err, godog.ErrSkip)
			logs := strings.Join(runtime.logs, "\n")
			assert.Contains(t, logs, tc.wantLog)
			if tc.cluster != "" {
				assert.Contains(t, logs, fmt.Sprintf(`"maxReplicas":%d`, loginAutoscalingMaxReplicas+1))
				assert.Contains(t, logs, fmt.Sprintf("expected size=%d enabled=false min=%d max=%d CPU=%d",
					loginAutoscalingInitialSize, loginAutoscalingInitialSize, loginAutoscalingMaxReplicas, loginAutoscalingTargetCPU))
			}
			assert.Zero(t, runtime.waits, "unsupported configuration must skip immediately")
			assert.False(t, steps.initialConfigCaptured)
		})
	}
}

func TestLoginHelmValuesVersionCompatibility(t *testing.T) {
	for _, tc := range []struct {
		version, valuesKey string
	}{
		{"5.0.0", "overrideValues"},
		{"5.0.1", "overrideValues"},
		{"5.1.0", "values"},
		{"5.10.0", "values"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			stop := errors.New("stop before reconciliation")
			response := `{}`
			runtime := &loginHelmFailureRuntime{waitErr: stop}
			runtime.kube = framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
				switch args[0] {
				case "get":
					return response, nil
				case "patch":
					var patch []struct {
						Op    string          `json:"op"`
						Value json.RawMessage `json:"value"`
					}
					require.NoError(t, json.Unmarshal([]byte(args[slices.Index(args, "-p")+1]), &patch))
					require.Len(t, patch, 2)
					if patch[1].Op == "remove" {
						response = `{}`
					} else {
						response = fmt.Sprintf(`{"spec":{"values":%s}}`, patch[1].Value)
					}
					return "", nil
				default:
					t.Fatalf("unexpected command: %v", args)
					return "", nil
				}
			})
			steps := NewLoginAutoscaling(&framework.ClusterInfo{TargetSoperatorVersion: tc.version},
				runtime, framework.NewKubectlClient(runtime))

			require.ErrorIs(t, steps.updateLoginHelmValues(t.Context(), 2, true, false), stop)
			assert.JSONEq(t, fmt.Sprintf(`{"spec":{"values":{"slurmCluster":{%q:{"slurmNodes":{"login":{"size":2,"autoscaling":{"enabled":true}}}}}}}}`, tc.valuesKey), response)

			require.ErrorIs(t, steps.updateLoginHelmValues(t.Context(), 2, false, true), stop)
			assert.JSONEq(t, `{}`, response, "restoration must remove settings added by the scenario")
		})
	}
}

func TestLoginHelmUpdateRetries(t *testing.T) {
	for _, tc := range []struct {
		name        string
		response    string
		wantPatches int
	}{
		{"resource version conflict", `{"metadata":{"resourceVersion":"2"},"spec":{"values":{"unrelated":"concurrent edit"}}}`, 2},
		{"connection reset before patch", `{"metadata":{"resourceVersion":"2"},"spec":{"values":{"unrelated":"concurrent edit"}}}`, 2},
		{"response lost after patch", `{"spec":{"values":{"slurmCluster":{"overrideValues":{"slurmNodes":{"login":{"size":1,"autoscaling":{"enabled":true}}}}}}}}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stop := errors.New("stop before reconciliation")
			var reads, patches int
			var lastPatch string
			runtime := &loginHelmFailureRuntime{waitErr: stop}
			runtime.kube = framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
				require.Equal(t, "helmreleases.helm.toolkit.fluxcd.io", args[1])
				switch args[0] {
				case "get":
					reads++
					if patches == 0 {
						return `{"metadata":{"resourceVersion":"1"}}`, nil
					}
					return tc.response, nil
				case "patch":
					patches++
					lastPatch = args[slices.Index(args, "-p")+1]
					if patches == 1 {
						return "", errors.New(tc.name)
					}
					return "", nil
				default:
					t.Fatalf("unexpected command: %v", args)
					return "", nil
				}
			})
			steps := LoginAutoscaling{loginWorkload: loginWorkload{
				info:    &framework.ClusterInfo{TargetSoperatorVersion: "5.0.0"},
				runtime: runtime,
			}}

			err := steps.changeFixedLoginSize(t.Context())

			require.ErrorIs(t, err, stop, "the update must complete before reconciliation")
			assert.GreaterOrEqual(t, reads, 2, "retry must read fresh values")
			assert.Equal(t, tc.wantPatches, patches)
			if tc.wantPatches > 1 {
				assert.Contains(t, lastPatch, "concurrent edit", "retry must preserve fresh values")
			}
		})
	}
}

func TestLoginAutoscalingCleanupAfterEnablementFailure(t *testing.T) {
	const original = `{"spec":{"values":{"slurmCluster":{"overrideValues":{"slurmNodes":{"login":{"size":2,"autoscaling":{"enabled":false}}}}}}}}`
	const enabled = `{"spec":{"values":{"slurmCluster":{"overrideValues":{"slurmNodes":{"login":{"size":2,"autoscaling":{"enabled":true}}}}}}}}`
	stop := errors.New("reconciliation interrupted")
	runtime := &loginHelmFailureRuntime{waitErr: stop}
	response := original
	var patches []string
	var pressureRemoved bool
	runtime.kube = framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "exec":
			pressureRemoved = true
			return "", nil
		case "get":
			require.Equal(t, "helmreleases.helm.toolkit.fluxcd.io", args[1])
			return response, nil
		case "patch":
			require.Equal(t, "helmreleases.helm.toolkit.fluxcd.io", args[1])
			patches = append(patches, args[slices.Index(args, "-p")+1])
			return "", nil
		default:
			t.Fatalf("unexpected command: %v", args)
			return "", nil
		}
	})
	var release loginHelmRelease
	require.NoError(t, json.Unmarshal([]byte(original), &release))
	steps := LoginAutoscaling{
		loginWorkload: loginWorkload{
			info:    &framework.ClusterInfo{TargetSoperatorVersion: "5.0.0"},
			runtime: runtime,
		},
		initialSize:       loginAutoscalingInitialSize,
		initialHelmValues: release.Spec.Values,
	}

	require.ErrorIs(t, steps.enableLoginAutoscaling(t.Context()), stop)
	require.True(t, steps.initialConfigCaptured)
	require.Len(t, patches, 1)
	assert.Contains(t, patches[0], `"enabled":true`)

	response = enabled
	steps.pressurePods = []string{"login-0"}
	steps.CleanupAndReset(t.Context())

	require.Len(t, patches, 2, "cleanup must attempt restoration after interrupted enablement")
	assert.Contains(t, patches[1], `"enabled":false`)
	assert.True(t, pressureRemoved)
	assert.False(t, steps.initialConfigCaptured)
	assert.Empty(t, steps.pressurePods)
	assert.Contains(t, strings.Join(runtime.logs, "\n"), stop.Error())
}

func TestLoginAutoscalingCleanupSkipsWaitAfterRestoreFailure(t *testing.T) {
	for _, suspended := range []bool{false, true} {
		t.Run(fmt.Sprint(suspended), func(t *testing.T) {
			runtime := &loginHelmFailureRuntime{}
			var patches int
			runtime.kube = framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
				require.Equal(t, "helmreleases.helm.toolkit.fluxcd.io", args[1], "failed restoration must not poll HPA or pods")
				switch args[0] {
				case "get":
					return fmt.Sprintf(`{"spec":{"suspend":%t,"values":{"slurmCluster":{"overrideValues":{"slurmNodes":{"login":{"size":1,"autoscaling":{"enabled":true}}}}}}}}`, suspended), nil
				case "patch":
					patches++
					return "", errors.New("patch unavailable")
				default:
					t.Fatalf("unexpected command: %v", args)
					return "", nil
				}
			})
			steps := LoginAutoscaling{
				loginWorkload: loginWorkload{
					info:    &framework.ClusterInfo{TargetSoperatorVersion: "5.0.0"},
					runtime: runtime,
				},
				initialConfigCaptured: true,
				initialSize:           loginAutoscalingInitialSize,
			}

			steps.CleanupAndReset(t.Context())

			assert.Equal(t, 1, runtime.waits, "failed restoration must not start reconciliation or workload waits")
			assert.False(t, steps.initialConfigCaptured)
			if suspended {
				assert.Zero(t, patches)
				assert.Contains(t, strings.Join(runtime.logs, "\n"), "suspended")
			} else {
				assert.Positive(t, patches)
				assert.Contains(t, strings.Join(runtime.logs, "\n"), "patch unavailable")
			}
			steps.CleanupAndReset(t.Context())
			assert.Equal(t, 1, runtime.waits, "repeated cleanup without captured state must do nothing")
		})
	}
}
