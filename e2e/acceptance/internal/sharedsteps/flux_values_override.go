package sharedsteps

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const (
	fluxUmbrellaRelease     = "soperator-fluxcd"
	fluxHelmReleaseResource = "helmreleases.helm.toolkit.fluxcd.io"
	fluxValuesKey           = "values.yaml"
	fluxValuesChangeTimeout = 5 * time.Minute
	// fluxValuesRestoreTimeout lets cleanup outlast an API outage: a failed restore leaves the change for
	// every later scenario.
	fluxValuesRestoreTimeout = 15 * time.Minute
)

// fluxOverrideConfigMaps are the umbrella values layers meant for manual overrides: the Soperator Pro one and
// the Managed Soperator one.
var fluxOverrideConfigMaps = []string{"soperator-fluxcd-values", "override-fluxcd-values"}

// nodeSetsReleaseConfigMaps are read by the NodeSets HelmRelease after the values the umbrella chart passes to it.
var nodeSetsReleaseConfigMaps = []string{"terraform-nodesets", "nodesets"}

type fluxValuesReference struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	ValuesKey  string `json:"valuesKey"`
	TargetPath string `json:"targetPath"`
	Optional   bool   `json:"optional"`
}

type fluxUmbrellaHelmRelease struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		Values     map[string]any        `json:"values"`
		ValuesFrom []fluxValuesReference `json:"valuesFrom"`
	} `json:"spec"`
}

type fluxValuesConfigMap struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Data     map[string]string `json:"data"`
}

// fluxValuesStack is the umbrella values in Flux merge order: the valuesFrom layers, then the inline values.
type fluxValuesStack struct {
	layers []string
	// override is the index of the manual override layer in layers.
	override int
	inline   map[string]any
}

// fluxValuesOverride changes NodeSet settings through the manual override layer of the umbrella HelmRelease,
// and restores what it changed there.
type fluxValuesOverride struct {
	runtime framework.Runtime
	// supportsOverrideValues is true for Soperator 5.0, whose umbrella chart passes nodesets.overrideValues to
	// the NodeSets release instead of nodesets.values when it is set.
	supportsOverrideValues bool

	original *string
	// written is the last override content the change wrote, and path the NodeSet list it copied there.
	written *string
	path    []string
	// applied is set before the first write, so a write whose response was lost is restored too.
	applied bool
}

func newFluxValuesOverride(runtime framework.Runtime, targetVersion string) *fluxValuesOverride {
	return &fluxValuesOverride{runtime: runtime, supportsOverrideValues: strings.HasPrefix(targetVersion, "5.0.")}
}

// setNodeConfig sets nodeConfig fields of one NodeSet and requests reconciliation of the umbrella HelmRelease.
func (o *fluxValuesOverride) setNodeConfig(ctx context.Context, nodeSetName string, nodeConfig map[string]any) error {
	if !o.supportsOverrideValues {
		if err := o.requireNoNodeSetsReleaseValues(ctx); err != nil {
			return err
		}
	}
	return o.update(ctx, fmt.Sprintf("set nodeConfig of NodeSet %s in the Flux override", nodeSetName), fluxValuesChangeTimeout, true,
		func(stack fluxValuesStack, _ *string) (*string, error) {
			desired, path, err := stack.withNodeSetNodeConfig(o.supportsOverrideValues, nodeSetName, nodeConfig)
			if err != nil {
				return nil, err
			}
			o.path = path
			return &desired, nil
		})
}

// restore undoes the change. When nobody else wrote the override since, it writes back the text found before the
// change; otherwise it puts back only the NodeSet list and keeps the other edits.
func (o *fluxValuesOverride) restore(ctx context.Context) error {
	if !o.applied {
		return nil
	}
	if err := o.update(ctx, "restore the Flux override", fluxValuesRestoreTimeout, false,
		func(_ fluxValuesStack, current *string) (*string, error) {
			return restoredOverride(current, o.original, o.written, o.path)
		}); err != nil {
		return err
	}
	o.applied = false
	o.original, o.written, o.path = nil, nil, nil
	return nil
}

// update writes the desired override content. A change also records the content it replaces and what it wrote.
func (o *fluxValuesOverride) update(
	ctx context.Context,
	description string,
	timeout time.Duration,
	change bool,
	desired func(stack fluxValuesStack, current *string) (*string, error),
) error {
	written := false
	// The first change records the values it replaces from the freshest read, until one of its writes lands.
	capture := change && !o.applied
	err := o.runtime.WaitFor(ctx, description, timeout, framework.DefaultRetryDelay,
		func(attemptCtx context.Context) (bool, error) {
			// Rebuild from a fresh read on every attempt, so a retry keeps concurrent edits.
			stack, override, valuesKey, err := o.readStack(attemptCtx)
			if err != nil {
				return false, err
			}
			var current *string
			if value, ok := override.Data[valuesKey]; ok {
				current = &value
			}
			want, err := desired(stack, current)
			if err != nil {
				return false, &framework.PermanentError{Err: fmt.Errorf("build values of ConfigMap %s: %w", override.Metadata.Name, err)}
			}
			// Equal values after a failed write mean that the write landed and only its response was lost.
			if equalOptionalStrings(current, want) {
				return true, nil
			}
			// A write rejected for a stale resourceVersion did not land, so the fresh values are the baseline.
			if capture {
				o.original = current
			}
			if change {
				o.written = want
			}
			o.applied = true
			written = true
			if err := o.writeConfigMap(attemptCtx, override, valuesKey, want); err != nil {
				return false, err
			}
			capture = false
			return true, nil
		})
	if err != nil {
		return err
	}
	if written {
		o.requestReconcile(ctx)
	}
	return nil
}

// restoredOverride returns the override content that undoes the change: the original text when the override
// still holds what the change wrote, and otherwise the current content with only the NodeSet list put back.
func restoredOverride(current, original, written *string, path []string) (*string, error) {
	if equalOptionalStrings(current, written) {
		return original, nil
	}
	values := make(map[string]map[string]any, 3)
	for name, raw := range map[string]*string{"current": current, "original": original, "written": written} {
		parsed, err := parseValues(ptr.Deref(raw, ""))
		if err != nil {
			return nil, fmt.Errorf("parse %s override values: %w", name, err)
		}
		values[name] = parsed
	}
	got := valuesAt(values["current"], path...)
	if reflect.DeepEqual(got, valuesAt(values["original"], path...)) {
		return current, nil
	}
	if !reflect.DeepEqual(got, valuesAt(values["written"], path...)) {
		return nil, fmt.Errorf("put back %s: it was changed by someone else after the scenario wrote it, restore it by hand",
			strings.Join(path, "."))
	}
	restoreValuesAt(values["current"], values["original"], path)
	// The override had no values key before the change, and nothing else was added since.
	if original == nil && len(values["current"]) == 0 {
		return original, nil
	}
	out, err := yaml.Marshal(values["current"])
	if err != nil {
		return nil, fmt.Errorf("marshal override values: %w", err)
	}
	return new(string(out)), nil
}

func (o *fluxValuesOverride) readStack(ctx context.Context) (fluxValuesStack, fluxValuesConfigMap, string, error) {
	stack := fluxValuesStack{override: -1}
	var override fluxValuesConfigMap
	var overrideKey string

	var release fluxUmbrellaHelmRelease
	output, err := o.runtime.Kubectl().Run(ctx, "get", fluxHelmReleaseResource, fluxUmbrellaRelease,
		"-n", clusterCreationHelmNamespace, "-o", "json")
	if err != nil {
		return stack, override, overrideKey, fmt.Errorf("get HelmRelease %s/%s: %w", clusterCreationHelmNamespace, fluxUmbrellaRelease, err)
	}
	if err := json.Unmarshal([]byte(output), &release); err != nil {
		return stack, override, overrideKey, fmt.Errorf("decode HelmRelease %s/%s: %w", clusterCreationHelmNamespace, fluxUmbrellaRelease, err)
	}

	for _, ref := range release.Spec.ValuesFrom {
		if ref.Kind != "ConfigMap" || ref.TargetPath != "" {
			return stack, override, overrideKey, &framework.PermanentError{Err: fmt.Errorf(
				"evaluate values of HelmRelease %s: valuesFrom %s %s is not a whole values ConfigMap", fluxUmbrellaRelease, ref.Kind, ref.Name)}
		}
		key := ref.ValuesKey
		if key == "" {
			key = fluxValuesKey
		}
		configMap, found, err := o.readConfigMap(ctx, ref.Name)
		if err != nil {
			return stack, override, overrideKey, err
		}
		isOverride := stack.override < 0 && slices.Contains(fluxOverrideConfigMaps, ref.Name)
		if !found && (!ref.Optional || isOverride) {
			return stack, override, overrideKey, &framework.PermanentError{Err: fmt.Errorf(
				"evaluate values of HelmRelease %s: ConfigMap %s/%s is missing", fluxUmbrellaRelease, clusterCreationHelmNamespace, ref.Name)}
		}
		if isOverride {
			stack.override = len(stack.layers)
			override = configMap
			overrideKey = key
		}
		stack.layers = append(stack.layers, configMap.Data[key])
	}
	if stack.override < 0 {
		return stack, override, overrideKey, &framework.PermanentError{Err: fmt.Errorf(
			"find the Flux override: HelmRelease %s reads none of ConfigMaps %s", fluxUmbrellaRelease, strings.Join(fluxOverrideConfigMaps, ", "))}
	}
	stack.inline = release.Spec.Values
	return stack, override, overrideKey, nil
}

// requireNoNodeSetsReleaseValues fails when the NodeSets HelmRelease reads a NodeSet list that wins over the
// list the umbrella chart passes to it.
func (o *fluxValuesOverride) requireNoNodeSetsReleaseValues(ctx context.Context) error {
	return o.runtime.WaitFor(ctx, "read the values of the NodeSets HelmRelease", fluxValuesChangeTimeout, framework.DefaultRetryDelay,
		func(attemptCtx context.Context) (bool, error) {
			for _, name := range nodeSetsReleaseConfigMaps {
				configMap, found, err := o.readConfigMap(attemptCtx, name)
				if err != nil {
					return false, err
				}
				if !found {
					continue
				}
				values, err := parseValues(configMap.Data[fluxValuesKey])
				if err != nil {
					return false, &framework.PermanentError{Err: fmt.Errorf("parse values of ConfigMap %s/%s: %w", clusterCreationHelmNamespace, name, err)}
				}
				if _, ok := values["nodesets"]; ok {
					return false, &framework.PermanentError{Err: fmt.Errorf(
						"change NodeSet settings through the Flux override: ConfigMap %s/%s sets NodeSets that win over it",
						clusterCreationHelmNamespace, name)}
				}
			}
			return true, nil
		})
}

func (o *fluxValuesOverride) readConfigMap(ctx context.Context, name string) (fluxValuesConfigMap, bool, error) {
	var configMap fluxValuesConfigMap
	// Callers retry around the whole read-modify-write, so a read does not retry by itself.
	output, err := o.runtime.Kubectl().Run(ctx, "get", "configmap", name,
		"-n", clusterCreationHelmNamespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return configMap, false, fmt.Errorf("get ConfigMap %s/%s: %w", clusterCreationHelmNamespace, name, err)
	}
	if strings.TrimSpace(output) == "" {
		return configMap, false, nil
	}
	if err := json.Unmarshal([]byte(output), &configMap); err != nil {
		return configMap, false, fmt.Errorf("decode ConfigMap %s/%s: %w", clusterCreationHelmNamespace, name, err)
	}
	return configMap, true, nil
}

func (o *fluxValuesOverride) writeConfigMap(ctx context.Context, configMap fluxValuesConfigMap, key string, values *string) error {
	patch, err := fluxValuesPatch(configMap, key, values)
	if err != nil {
		return err
	}
	if _, err := o.runtime.Kubectl().Run(ctx, "patch", "configmap", configMap.Metadata.Name,
		"-n", clusterCreationHelmNamespace, "--type=json", "-p", patch); err != nil {
		return fmt.Errorf("patch ConfigMap %s/%s: %w", clusterCreationHelmNamespace, configMap.Metadata.Name, err)
	}
	return nil
}

// fluxValuesPatch replaces one values key, and applies only if nobody changed the ConfigMap since it was read.
func fluxValuesPatch(configMap fluxValuesConfigMap, key string, values *string) (string, error) {
	path := "/data/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
	patch := []map[string]any{
		{"op": "test", "path": "/metadata/resourceVersion", "value": configMap.Metadata.ResourceVersion},
	}
	switch {
	case values == nil:
		patch = append(patch, map[string]any{"op": "remove", "path": path})
	case configMap.Data == nil:
		patch = append(patch, map[string]any{"op": "add", "path": "/data", "value": map[string]string{key: *values}})
	default:
		patch = append(patch, map[string]any{"op": "add", "path": path, "value": *values})
	}
	data, err := json.Marshal(patch)
	if err != nil {
		return "", fmt.Errorf("marshal the patch of ConfigMap %s: %w", configMap.Metadata.Name, err)
	}
	return string(data), nil
}

// requestReconcile makes Flux apply the changed values now instead of at its next interval, so a failed request
// only delays the change.
func (o *fluxValuesOverride) requestReconcile(ctx context.Context) {
	if _, err := o.runtime.Kubectl().Run(ctx, "annotate", fluxHelmReleaseResource, fluxUmbrellaRelease,
		"-n", clusterCreationHelmNamespace, "--overwrite",
		"reconcile.fluxcd.io/requestedAt="+time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		o.runtime.Logf("Flux override: request reconciliation of HelmRelease %s/%s: %v", clusterCreationHelmNamespace, fluxUmbrellaRelease, err)
	}
}

// withNodeSetNodeConfig returns the override layer with nodeConfig fields of one NodeSet changed. The umbrella
// chart takes the NodeSet list as a whole, so the override carries a copy of the effective list.
func (s fluxValuesStack) withNodeSetNodeConfig(supportsOverrideValues bool, nodeSetName string, nodeConfig map[string]any) (string, []string, error) {
	layers := make([]map[string]any, 0, len(s.layers))
	for i, raw := range s.layers {
		values, err := parseValues(raw)
		if err != nil {
			return "", nil, fmt.Errorf("parse values layer %d: %w", i, err)
		}
		layers = append(layers, values)
	}
	merged := s.merge(layers)

	key := "values"
	if supportsOverrideValues {
		if overrideValues, ok := valuesAt(merged, "nodesets", "overrideValues").(map[string]any); ok && len(overrideValues) > 0 {
			key = "overrideValues"
		}
	}
	path := []string{"nodesets", key, "nodesets"}
	list, ok := valuesAt(merged, path...).([]any)
	if !ok || len(list) == 0 {
		return "", nil, fmt.Errorf("find the NodeSet list at %s", strings.Join(path, "."))
	}

	copied, err := deepCopyValues(list)
	if err != nil {
		return "", nil, err
	}
	nodeSets, _ := copied.([]any)
	found := false
	for _, item := range nodeSets {
		entry, ok := item.(map[string]any)
		if !ok || entry["name"] != nodeSetName {
			continue
		}
		config, _ := entry["nodeConfig"].(map[string]any)
		if config == nil {
			config = make(map[string]any)
		}
		maps.Copy(config, nodeConfig)
		entry["nodeConfig"] = config
		found = true
	}
	if !found {
		return "", nil, fmt.Errorf("find NodeSet %s at %s", nodeSetName, strings.Join(path, "."))
	}

	override := layers[s.override]
	setValuesAt(override, nodeSets, path...)
	if effective := valuesAt(s.merge(layers), path...); !reflect.DeepEqual(effective, any(nodeSets)) {
		return "", nil, fmt.Errorf("set %s: a values layer read after the override replaces the NodeSet list", strings.Join(path, "."))
	}
	out, err := yaml.Marshal(override)
	if err != nil {
		return "", nil, fmt.Errorf("marshal override values: %w", err)
	}
	return string(out), path, nil
}

func (s fluxValuesStack) merge(layers []map[string]any) map[string]any {
	merged := make(map[string]any)
	for _, layer := range layers {
		merged = mergeValues(merged, layer)
	}
	if s.inline != nil {
		merged = mergeValues(merged, s.inline)
	}
	return merged
}

func parseValues(raw string) (map[string]any, error) {
	var values map[string]any
	if err := yaml.Unmarshal([]byte(raw), &values); err != nil {
		return nil, err
	}
	if values == nil {
		values = make(map[string]any)
	}
	return values, nil
}

// mergeValues merges maps key by key and replaces everything else, as Flux does with values layers.
func mergeValues(base, override map[string]any) map[string]any {
	merged := maps.Clone(base)
	if merged == nil {
		merged = make(map[string]any, len(override))
	}
	for key, value := range override {
		baseMap, baseIsMap := merged[key].(map[string]any)
		overrideMap, overrideIsMap := value.(map[string]any)
		if baseIsMap && overrideIsMap {
			merged[key] = mergeValues(baseMap, overrideMap)
			continue
		}
		merged[key] = value
	}
	return merged
}

func valuesAt(values map[string]any, path ...string) any {
	var current any = values
	for _, key := range path {
		next, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = next[key]
	}
	return current
}

func setValuesAt(values map[string]any, value any, path ...string) {
	current := values
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[key] = next
		}
		current = next
	}
	current[path[len(path)-1]] = value
}

// restoreValuesAt sets path in current to its value in original, or removes it when original lacks it. Maps
// that held only the path and did not exist in original are removed too.
func restoreValuesAt(current, original map[string]any, path []string) {
	key := path[0]
	value, existed := original[key]
	if len(path) == 1 {
		if existed {
			current[key] = value
		} else {
			delete(current, key)
		}
		return
	}
	child, ok := current[key].(map[string]any)
	if !ok {
		return
	}
	originalChild, _ := value.(map[string]any)
	restoreValuesAt(child, originalChild, path[1:])
	if len(child) == 0 {
		if !existed {
			delete(current, key)
		} else if value == nil {
			current[key] = nil
		}
	}
}

func deepCopyValues(value any) (any, error) {
	data, err := yaml.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("copy values: %w", err)
	}
	var copied any
	if err := yaml.Unmarshal(data, &copied); err != nil {
		return nil, fmt.Errorf("copy values: %w", err)
	}
	return copied, nil
}

func equalOptionalStrings(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
