package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const fluxTestBaseValues = `nodesets:
  enabled: true
  values:
    nodesets:
      - name: worker
        replicas: 2
        gpu:
          enabled: true
      - name: worker-cpu
        replicas: 3
        ephemeralNodes: true
        nodeConfig:
          autoResume: false
          features: [cpu]
slurmCluster:
  values:
    clusterName: soperator
`

func fluxTestNodeSets(t *testing.T, values, key string) []any {
	t.Helper()
	parsed, err := parseValues(values)
	require.NoError(t, err)
	list, ok := valuesAt(parsed, "nodesets", key, "nodesets").([]any)
	require.True(t, ok, "nodesets.%s.nodesets in %s", key, values)
	return list
}

// fluxTestNodeConfig returns the nodeConfig of the worker-cpu NodeSet.
func fluxTestNodeConfig(t *testing.T, nodeSets []any) map[string]any {
	t.Helper()
	for _, item := range nodeSets {
		entry := item.(map[string]any)
		if entry["name"] == "worker-cpu" {
			config, _ := entry["nodeConfig"].(map[string]any)
			return config
		}
	}
	t.Fatalf("NodeSet worker-cpu is missing")
	return nil
}

func TestWithNodeSetNodeConfigCopiesTheEffectiveNodeSetList(t *testing.T) {
	stack := fluxValuesStack{
		layers:   []string{fluxTestBaseValues, "observability:\n  enabled: false\n", ""},
		override: 1,
	}

	out, path, err := stack.withNodeSetNodeConfig(false, "worker-cpu", map[string]any{"autoResume": true, "autoSuspendSeconds": 0})
	require.NoError(t, err)
	assert.Equal(t, []string{"nodesets", "values", "nodesets"}, path)

	override, err := parseValues(out)
	require.NoError(t, err)
	assert.Equal(t, false, valuesAt(override, "observability", "enabled"), "other override values stay")
	assert.Nil(t, valuesAt(override, "slurmCluster"), "only the NodeSet list is copied from the base values")
	nodeSets := fluxTestNodeSets(t, out, "values")
	require.Len(t, nodeSets, 2, "the override carries the whole list, because lists are replaced")
	assert.Equal(t, map[string]any{"name": "worker", "replicas": 2, "gpu": map[string]any{"enabled": true}}, nodeSets[0])
	assert.Equal(t, map[string]any{"autoResume": true, "autoSuspendSeconds": 0, "features": []any{"cpu"}},
		fluxTestNodeConfig(t, nodeSets))

	base := fluxTestNodeSets(t, stack.layers[0], "values")
	assert.Equal(t, map[string]any{"autoResume": false, "features": []any{"cpu"}}, fluxTestNodeConfig(t, base),
		"the base layer is not changed")
}

func TestWithNodeSetNodeConfigKeepsTheListAlreadyInTheOverride(t *testing.T) {
	override := `nodesets:
  values:
    nodesets:
      - name: worker-cpu
        replicas: 1
        ephemeralNodes: true
`
	stack := fluxValuesStack{layers: []string{fluxTestBaseValues, override}, override: 1}

	out, _, err := stack.withNodeSetNodeConfig(false, "worker-cpu", map[string]any{"autoResume": true})
	require.NoError(t, err)

	nodeSets := fluxTestNodeSets(t, out, "values")
	require.Len(t, nodeSets, 1)
	assert.Equal(t, map[string]any{"name": "worker-cpu", "replicas": 1, "ephemeralNodes": true,
		"nodeConfig": map[string]any{"autoResume": true}}, nodeSets[0])
}

func TestWithNodeSetNodeConfigUsesOverrideValuesOnSoperator50(t *testing.T) {
	base := strings.Replace(fluxTestBaseValues, "  values:\n    nodesets:", "  overrideValues:\n    nodesets:", 1)
	stack := fluxValuesStack{layers: []string{base, ""}, override: 1}

	out, path, err := stack.withNodeSetNodeConfig(true, "worker-cpu", map[string]any{"autoResume": true})
	require.NoError(t, err)
	assert.Equal(t, []string{"nodesets", "overrideValues", "nodesets"}, path)
	assert.Equal(t, true, fluxTestNodeConfig(t, fluxTestNodeSets(t, out, "overrideValues"))["autoResume"])

	_, _, err = stack.withNodeSetNodeConfig(false, "worker-cpu", map[string]any{"autoResume": true})
	require.ErrorContains(t, err, "nodesets.values.nodesets", "only the 5.0 chart reads nodesets.overrideValues")

	stack.layers[0] = fluxTestBaseValues
	out, _, err = stack.withNodeSetNodeConfig(true, "worker-cpu", map[string]any{"autoResume": true})
	require.NoError(t, err)
	assert.Equal(t, true, fluxTestNodeConfig(t, fluxTestNodeSets(t, out, "values"))["autoResume"],
		"the 5.0 chart reads nodesets.values when overrideValues is empty")
}

func TestWithNodeSetNodeConfigRejectsValuesThatWinOverTheOverride(t *testing.T) {
	later := "nodesets:\n  values:\n    nodesets:\n      - name: worker-cpu\n"
	for _, tc := range []struct {
		name  string
		stack fluxValuesStack
		want  string
	}{
		{
			name:  "later valuesFrom layer",
			stack: fluxValuesStack{layers: []string{fluxTestBaseValues, "", later}, override: 1},
			want:  "a values layer read after the override replaces the NodeSet list",
		},
		{
			name: "inline values",
			stack: fluxValuesStack{layers: []string{fluxTestBaseValues, ""}, override: 1, inline: map[string]any{
				"nodesets": map[string]any{"values": map[string]any{"nodesets": []any{map[string]any{"name": "worker-cpu"}}}},
			}},
			want: "a values layer read after the override replaces the NodeSet list",
		},
		{
			name:  "unknown NodeSet",
			stack: fluxValuesStack{layers: []string{strings.ReplaceAll(fluxTestBaseValues, "worker-cpu", "other"), ""}, override: 1},
			want:  "find NodeSet worker-cpu at nodesets.values.nodesets",
		},
		{
			name:  "no NodeSet list",
			stack: fluxValuesStack{layers: []string{"nodesets:\n  enabled: true\n", ""}, override: 1},
			want:  "find the NodeSet list at nodesets.values.nodesets",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := tc.stack.withNodeSetNodeConfig(false, "worker-cpu", map[string]any{"autoResume": true})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestFluxValuesPatch(t *testing.T) {
	values := "a: 1\n"
	configMap := fluxValuesConfigMap{Data: map[string]string{"values.yaml": "old"}}
	configMap.Metadata.Name = "soperator-fluxcd-values"
	configMap.Metadata.ResourceVersion = "42"

	for _, tc := range []struct {
		name      string
		configMap fluxValuesConfigMap
		values    *string
		want      string
	}{
		{"replace", configMap, &values, `[{"op":"test","path":"/metadata/resourceVersion","value":"42"},{"op":"add","path":"/data/values.yaml","value":"a: 1\n"}]`},
		{"remove", configMap, nil, `[{"op":"test","path":"/metadata/resourceVersion","value":"42"},{"op":"remove","path":"/data/values.yaml"}]`},
		{"no data", fluxValuesConfigMap{Metadata: configMap.Metadata}, &values,
			`[{"op":"test","path":"/metadata/resourceVersion","value":"42"},{"op":"add","path":"/data","value":{"values.yaml":"a: 1\n"}}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch, err := fluxValuesPatch(tc.configMap, "values.yaml", tc.values)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, patch)
		})
	}
}

// fluxTestCluster serves the umbrella HelmRelease and its values ConfigMaps, and applies JSON patches to them.
type fluxTestCluster struct {
	t          *testing.T
	valuesFrom string
	configMaps map[string]*fluxValuesConfigMap
	version    int
	patches    int
	// losePatches lists patches, counted from 1, that apply but report a failure, as a lost response does.
	losePatches   map[int]bool
	reconciles    int
	reconcileFail bool
}

func newFluxTestCluster(t *testing.T, valuesFrom string, configMaps map[string]string) *fluxTestCluster {
	cluster := &fluxTestCluster{t: t, valuesFrom: valuesFrom, configMaps: make(map[string]*fluxValuesConfigMap)}
	for name, values := range configMaps {
		cluster.version++
		configMap := &fluxValuesConfigMap{Data: map[string]string{fluxValuesKey: values}}
		configMap.Metadata.Name = name
		configMap.Metadata.ResourceVersion = strconv.Itoa(cluster.version)
		cluster.configMaps[name] = configMap
	}
	return cluster
}

func (c *fluxTestCluster) run(_ context.Context, args ...string) (string, error) {
	switch {
	case args[0] == "get" && args[1] == fluxHelmReleaseResource:
		return fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"valuesFrom":%s}}`, fluxUmbrellaRelease, c.valuesFrom), nil
	case args[0] == "get" && args[1] == "configmap":
		configMap, found := c.configMaps[args[2]]
		if !found {
			return "", nil
		}
		data, err := json.Marshal(configMap)
		return string(data), err
	case args[0] == "patch" && args[1] == "configmap":
		c.patches++
		if err := c.applyPatch(args[2], args[slices.Index(args, "-p")+1]); err != nil {
			return "", err
		}
		if c.losePatches[c.patches] {
			return "", errors.New("connection reset")
		}
		return "", nil
	case args[0] == "annotate" && args[1] == fluxHelmReleaseResource:
		c.reconciles++
		if c.reconcileFail {
			return "", errors.New("forbidden")
		}
		return "", nil
	}
	c.t.Fatalf("unexpected kubectl command: %v", args)
	return "", nil
}

func (c *fluxTestCluster) applyPatch(name, raw string) error {
	var ops []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	}
	require.NoError(c.t, json.Unmarshal([]byte(raw), &ops))
	configMap := c.configMaps[name]
	for _, op := range ops {
		switch {
		case op.Op == "test" && op.Path == "/metadata/resourceVersion":
			var version string
			require.NoError(c.t, json.Unmarshal(op.Value, &version))
			if version != configMap.Metadata.ResourceVersion {
				return errors.New("the server rejected our request due to an error in our request")
			}
		case op.Op == "add" && op.Path == "/data/"+fluxValuesKey:
			var values string
			require.NoError(c.t, json.Unmarshal(op.Value, &values))
			configMap.Data[fluxValuesKey] = values
		case op.Op == "remove" && op.Path == "/data/"+fluxValuesKey:
			delete(configMap.Data, fluxValuesKey)
		default:
			c.t.Fatalf("unexpected patch operation: %+v", op)
		}
	}
	c.version++
	configMap.Metadata.ResourceVersion = strconv.Itoa(c.version)
	return nil
}

// fluxTestRuntime retries a condition a few times, as Runtime.WaitFor does, and stops on a permanent error.
type fluxTestRuntime struct {
	framework.Runtime
	kube     framework.ArgsScope
	timeouts map[string]time.Duration
	logs     []string
}

func (r *fluxTestRuntime) Kubectl() framework.ArgsScope { return r.kube }
func (r *fluxTestRuntime) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func (r *fluxTestRuntime) WaitFor(ctx context.Context, description string, timeout, _ time.Duration, condition func(context.Context) (bool, error)) error {
	if r.timeouts == nil {
		r.timeouts = make(map[string]time.Duration)
	}
	r.timeouts[description] = timeout
	var err error
	for range 3 {
		var done bool
		done, err = condition(ctx)
		var permanent *framework.PermanentError
		if errors.As(err, &permanent) {
			return err
		}
		if done && err == nil {
			return nil
		}
	}
	return err
}

const fluxTestProValuesFrom = `[
	{"kind":"ConfigMap","name":"terraform-fluxcd-values","valuesKey":"values.yaml"},
	{"kind":"ConfigMap","name":"soperator-fluxcd-values","valuesKey":"values.yaml","optional":true},
	{"kind":"ConfigMap","name":"terraform-opentelemetry-collector","valuesKey":"values.yaml","optional":true}]`

const fluxTestOriginalOverride = "# kept verbatim\nobservability: {enabled: false}\n"

func TestFluxValuesOverrideChangesAndRestoresTheOverride(t *testing.T) {
	for _, tc := range []struct {
		name           string
		valuesFrom     string
		overrideName   string
		version        string
		loseFirstPatch bool
		wantPatches    int
	}{
		{name: "Soperator Pro", valuesFrom: fluxTestProValuesFrom, overrideName: "soperator-fluxcd-values", version: "6.0.0", wantPatches: 2},
		{
			name: "Managed Soperator",
			valuesFrom: `[{"kind":"ConfigMap","name":"base-fluxcd-values"},
				{"kind":"ConfigMap","name":"override-fluxcd-values"}]`,
			overrideName: "override-fluxcd-values", version: "5.0.1", wantPatches: 2,
		},
		{name: "lost patch response", valuesFrom: fluxTestProValuesFrom, overrideName: "soperator-fluxcd-values", version: "6.0.0",
			loseFirstPatch: true, wantPatches: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := "terraform-fluxcd-values"
			if tc.overrideName == "override-fluxcd-values" {
				base = "base-fluxcd-values"
			}
			cluster := newFluxTestCluster(t, tc.valuesFrom, map[string]string{
				base:            fluxTestBaseValues,
				tc.overrideName: fluxTestOriginalOverride,
			})
			cluster.losePatches = map[int]bool{1: tc.loseFirstPatch}
			runtime := &fluxTestRuntime{kube: framework.NewArgsScope(cluster.run)}
			override := newFluxValuesOverride(runtime, tc.version)

			require.NoError(t, override.setNodeConfig(t.Context(), "worker-cpu", map[string]any{"autoResume": true, "autoSuspendSeconds": 0}))
			changed := cluster.configMaps[tc.overrideName].Data[fluxValuesKey]
			assert.Equal(t, map[string]any{"autoResume": true, "autoSuspendSeconds": 0, "features": []any{"cpu"}},
				fluxTestNodeConfig(t, fluxTestNodeSets(t, changed, "values")))
			assert.Equal(t, fluxTestBaseValues, cluster.configMaps[base].Data[fluxValuesKey], "the base values are not changed")
			assert.Equal(t, 1, cluster.reconciles, "Flux must apply the change without waiting for its interval")

			require.NoError(t, override.restore(t.Context()))
			assert.Equal(t, fluxTestOriginalOverride, cluster.configMaps[tc.overrideName].Data[fluxValuesKey], "restore writes the original verbatim")
			assert.Equal(t, tc.wantPatches, cluster.patches)
			assert.Equal(t, 2, cluster.reconciles)
			assert.Equal(t, fluxValuesRestoreTimeout, runtime.timeouts["restore the Flux override"], "cleanup outlasts an API outage")

			require.NoError(t, override.restore(t.Context()), "a second restore is a no-op")
			assert.Equal(t, tc.wantPatches, cluster.patches)
		})
	}
}

func TestFluxValuesOverrideRestoresAfterAConcurrentEdit(t *testing.T) {
	cluster := newFluxTestCluster(t, fluxTestProValuesFrom, map[string]string{
		"terraform-fluxcd-values": fluxTestBaseValues,
		"soperator-fluxcd-values": fluxTestOriginalOverride,
	})
	runtime := &fluxTestRuntime{}
	edited := false
	runtime.kube = framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "patch" && !edited {
			// Someone changes the ConfigMap between the read and the write.
			edited = true
			configMap := cluster.configMaps["soperator-fluxcd-values"]
			configMap.Data[fluxValuesKey] += "concurrent: edit\n"
			cluster.version++
			configMap.Metadata.ResourceVersion = strconv.Itoa(cluster.version)
		}
		return cluster.run(ctx, args...)
	})
	override := newFluxValuesOverride(runtime, "6.0.0")

	require.NoError(t, override.setNodeConfig(t.Context(), "worker-cpu", map[string]any{"autoResume": true}))
	changed, err := parseValues(cluster.configMaps["soperator-fluxcd-values"].Data[fluxValuesKey])
	require.NoError(t, err)
	assert.Equal(t, "edit", changed["concurrent"], "the retry builds on the fresh values")

	require.NoError(t, override.restore(t.Context()))
	assert.Equal(t, fluxTestOriginalOverride+"concurrent: edit\n", cluster.configMaps["soperator-fluxcd-values"].Data[fluxValuesKey],
		"restore keeps the values found right before the change")
}

func TestFluxValuesOverrideFailsWithoutAnOverrideItCanWin(t *testing.T) {
	for _, tc := range []struct {
		name       string
		valuesFrom string
		configMaps map[string]string
		want       string
	}{
		{
			name:       "no override layer",
			valuesFrom: `[{"kind":"ConfigMap","name":"terraform-fluxcd-values"}]`,
			configMaps: map[string]string{"terraform-fluxcd-values": fluxTestBaseValues},
			want:       "reads none of ConfigMaps soperator-fluxcd-values, override-fluxcd-values",
		},
		{
			name:       "missing override ConfigMap",
			valuesFrom: fluxTestProValuesFrom,
			configMaps: map[string]string{"terraform-fluxcd-values": fluxTestBaseValues},
			want:       "ConfigMap flux-system/soperator-fluxcd-values is missing",
		},
		{
			name:       "values from a Secret",
			valuesFrom: `[{"kind":"Secret","name":"values"},{"kind":"ConfigMap","name":"soperator-fluxcd-values"}]`,
			configMaps: map[string]string{"soperator-fluxcd-values": fluxTestBaseValues},
			want:       "valuesFrom Secret values is not a whole values ConfigMap",
		},
		{
			name:       "NodeSets release values",
			valuesFrom: fluxTestProValuesFrom,
			configMaps: map[string]string{
				"terraform-fluxcd-values": fluxTestBaseValues,
				"soperator-fluxcd-values": "",
				"terraform-nodesets":      "nodesets:\n  - name: worker-cpu\n",
			},
			want: "ConfigMap flux-system/terraform-nodesets sets NodeSets that win over it",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newFluxTestCluster(t, tc.valuesFrom, tc.configMaps)
			override := newFluxValuesOverride(&fluxTestRuntime{kube: framework.NewArgsScope(cluster.run)}, "6.0.0")

			require.ErrorContains(t, override.setNodeConfig(t.Context(), "worker-cpu", map[string]any{"autoResume": true}), tc.want)
			assert.Zero(t, cluster.patches)
			require.NoError(t, override.restore(t.Context()), "nothing was changed, so there is nothing to restore")
			assert.Zero(t, cluster.patches)
		})
	}
}

func TestMergeValuesReplacesListsAndMergesMaps(t *testing.T) {
	var base, override map[string]any
	require.NoError(t, yaml.Unmarshal([]byte("a: {b: 1, c: [1, 2]}\nd: x\n"), &base))
	require.NoError(t, yaml.Unmarshal([]byte("a: {c: [3]}\ne: y\n"), &override))

	assert.Equal(t, map[string]any{"a": map[string]any{"b": 1, "c": []any{3}}, "d": "x", "e": "y"}, mergeValues(base, override))
	assert.Equal(t, map[string]any{"b": 1, "c": []any{1, 2}}, base["a"], "merging does not change the base")
}

func TestFluxValuesOverrideRestoreKeepsEditsMadeDuringTheScenario(t *testing.T) {
	for _, tc := range []struct {
		name        string
		losePatches map[int]bool
	}{
		{name: "restore applies"},
		{name: "restore response lost", losePatches: map[int]bool{2: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newFluxTestCluster(t, fluxTestProValuesFrom, map[string]string{
				"terraform-fluxcd-values": fluxTestBaseValues,
				"soperator-fluxcd-values": fluxTestOriginalOverride,
			})
			cluster.losePatches = tc.losePatches
			override := newFluxValuesOverride(&fluxTestRuntime{kube: framework.NewArgsScope(cluster.run)}, "6.0.0")
			require.NoError(t, override.setNodeConfig(t.Context(), "worker-cpu", map[string]any{"autoResume": true}))

			// An operator adds a value while the scenario runs.
			configMap := cluster.configMaps["soperator-fluxcd-values"]
			configMap.Data[fluxValuesKey] += "slurmCluster:\n  values:\n    debug: true\n"
			cluster.version++
			configMap.Metadata.ResourceVersion = strconv.Itoa(cluster.version)

			require.NoError(t, override.restore(t.Context()))
			restored, err := parseValues(configMap.Data[fluxValuesKey])
			require.NoError(t, err)
			assert.Equal(t, map[string]any{
				"observability": map[string]any{"enabled": false},
				"slurmCluster":  map[string]any{"values": map[string]any{"debug": true}},
			}, restored, "only the NodeSet list the scenario added is removed")
			assert.Equal(t, 2, cluster.patches)
		})
	}
}

func TestFluxValuesOverrideRestoreReportsAConflictingNodeSetEdit(t *testing.T) {
	cluster := newFluxTestCluster(t, fluxTestProValuesFrom, map[string]string{
		"terraform-fluxcd-values": fluxTestBaseValues,
		"soperator-fluxcd-values": fluxTestOriginalOverride,
	})
	override := newFluxValuesOverride(&fluxTestRuntime{kube: framework.NewArgsScope(cluster.run)}, "6.0.0")
	require.NoError(t, override.setNodeConfig(t.Context(), "worker-cpu", map[string]any{"autoResume": true}))

	// An operator changes the NodeSet list that the scenario copied into the override.
	configMap := cluster.configMaps["soperator-fluxcd-values"]
	edited := strings.Replace(configMap.Data[fluxValuesKey], "replicas: 3", "replicas: 4", 1)
	require.NotEqual(t, configMap.Data[fluxValuesKey], edited)
	configMap.Data[fluxValuesKey] = edited
	cluster.version++
	configMap.Metadata.ResourceVersion = strconv.Itoa(cluster.version)

	require.ErrorContains(t, override.restore(t.Context()), "put back nodesets.values.nodesets: it was changed by someone else")
	assert.Equal(t, edited, configMap.Data[fluxValuesKey], "a conflicting edit is not overwritten")
	assert.Equal(t, 1, cluster.patches)
}

func TestFluxValuesOverrideReconcileRequestIsBestEffort(t *testing.T) {
	cluster := newFluxTestCluster(t, fluxTestProValuesFrom, map[string]string{
		"terraform-fluxcd-values": fluxTestBaseValues,
		"soperator-fluxcd-values": fluxTestOriginalOverride,
	})
	cluster.reconcileFail = true
	runtime := &fluxTestRuntime{kube: framework.NewArgsScope(cluster.run)}
	override := newFluxValuesOverride(runtime, "6.0.0")

	require.NoError(t, override.setNodeConfig(t.Context(), "worker-cpu", map[string]any{"autoResume": true}),
		"Flux applies the values at its next interval anyway")
	require.NoError(t, override.restore(t.Context()))
	assert.Equal(t, fluxTestOriginalOverride, cluster.configMaps["soperator-fluxcd-values"].Data[fluxValuesKey])
	assert.Len(t, runtime.logs, 2)
}

func TestRestoredOverride(t *testing.T) {
	path := []string{"nodesets", "values", "nodesets"}
	original := "a: 1\n"
	written := "a: 1\nnodesets:\n  values:\n    nodesets:\n      - name: worker-cpu\n"
	for _, tc := range []struct {
		name     string
		current  *string
		original *string
		want     *string
		wantErr  string
	}{
		{name: "unchanged since the write", current: &written, original: &original, want: &original},
		{name: "unchanged since the write, no original key", current: &written},
		{name: "already restored", current: new("a: 2\n"), original: &original, want: new("a: 2\n")},
		{name: "edited elsewhere", current: new(written + "b: 2\n"), original: &original, want: new("a: 1\nb: 2\n")},
		{name: "only the scenario's list is left", current: new("nodesets:\n  values:\n    nodesets:\n      - name: worker-cpu\n")},
		{name: "list edited elsewhere", current: new("a: 1\nnodesets:\n  values:\n    nodesets:\n      - name: other\n"), original: &original,
			wantErr: "changed by someone else"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := restoredOverride(tc.current, tc.original, &written, path)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
