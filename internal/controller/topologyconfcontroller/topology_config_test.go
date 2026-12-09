package topologyconfcontroller

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/controller/topologyconfcontroller/topology"
	"nebius.ai/slurm-operator/internal/utils/jailedpayload"
)

var testTopologyConfigKey = client.ObjectKey{Namespace: "soperator", Name: "slurm-topology-config"}

var testCluster = &slurmv1.SlurmCluster{ObjectMeta: metav1.ObjectMeta{Name: "slurm", Namespace: "soperator", UID: "cluster-uid"}}

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, slurmv1.AddToScheme(scheme))
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	return scheme
}

// newTestTopologyConfig builds a topologyConfig over a fake client holding objects and loads what
// is published.
func newTestTopologyConfig(t *testing.T, objects ...client.Object) (*topologyConfig, client.Client) {
	t.Helper()
	scheme := newTestScheme(t)
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.JailedConfig{}).
		WithObjects(objects...).
		Build()
	config := newTopologyConfig(fakeClient, scheme, testCluster)
	require.NoError(t, config.load(context.Background()))
	return config, fakeClient
}

// flatTopology is a flat topology with the given name; another name renders another file.
func flatTopology(t *testing.T, name string) *topology.MultiTopology {
	t.Helper()
	spec, err := topology.NewSpec(name, "flat", true, nil, []string{"cpu"})
	require.NoError(t, err)
	nodeSet, err := topology.NewNodeSet("cpu", 2, "", nil)
	require.NoError(t, err)
	topo, err := topology.NewMultiTopology([]topology.Spec{spec}, []topology.NodeSet{nodeSet})
	require.NoError(t, err)
	return topo
}

func getJailedConfig(t *testing.T, c client.Client) *v1alpha1.JailedConfig {
	t.Helper()
	jailedConfig := &v1alpha1.JailedConfig{}
	require.NoError(t, c.Get(context.Background(), testTopologyConfigKey, jailedConfig))
	return jailedConfig
}

func getTopologyConfigMap(t *testing.T, c client.Client) *corev1.ConfigMap {
	t.Helper()
	configMap := &corev1.ConfigMap{}
	require.NoError(t, c.Get(context.Background(), testTopologyConfigKey, configMap))
	return configMap
}

func publishedKeys(t *testing.T, c client.Client) jailedpayload.ReconfigureKeys {
	t.Helper()
	return jailedpayload.ReconfigureKeysOf(getTopologyConfigMap(t, c))
}

// renewedKey is the value a key renewed by the last publish has, given the keys before it.
func renewedKey(t *testing.T, c client.Client, before jailedpayload.ReconfigureKeys) string {
	t.Helper()
	return before.Next(jailedpayload.ContentKey(getTopologyConfigMap(t, c)))
}

func assertOwnedByTestCluster(t *testing.T, object client.Object) {
	t.Helper()
	require.Len(t, object.GetOwnerReferences(), 1)
	owner := object.GetOwnerReferences()[0]
	assert.Equal(t, "SlurmCluster", owner.Kind)
	assert.Equal(t, testCluster.Name, owner.Name)
	assert.Equal(t, testCluster.UID, owner.UID)
	assert.True(t, *owner.Controller)
}

func Test_newTopologyConfig_Basic(t *testing.T) {
	config, _ := newTestTopologyConfig(t)
	assert.Equal(t, testTopologyConfigKey, config.key)
	assert.Equal(t, testCluster, config.owner)
	assert.Nil(t, config.published, "nothing published yet")
}

func Test_topologyConfig_currentTopology_Basic(t *testing.T) {
	ctx := context.Background()
	config, _ := newTestTopologyConfig(t)
	current, err := config.currentTopology()
	require.NoError(t, err)
	assert.Empty(t, current, "no ConfigMap")

	topo := flatTopology(t, "flat")
	require.NoError(t, config.publish(ctx, topo, topology.ChangeRestructured))
	current, err = config.currentTopology()
	require.NoError(t, err)
	assert.Equal(t, topology.ChangeIdentical, topo.ChangeFrom(&current))

	config, _ = newTestTopologyConfig(t, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: testTopologyConfigKey.Name, Namespace: testTopologyConfigKey.Namespace},
		Data:       map[string]string{consts.ConfigMapKeyTopologyYAML: "- not: [closed"},
	})
	_, err = config.currentTopology()
	require.ErrorContains(t, err, "parse topology.yaml")
}

func Test_topologyConfig_publish_Basic(t *testing.T) {
	ctx := context.Background()
	config, c := newTestTopologyConfig(t)

	require.NoError(t, config.publish(ctx, flatTopology(t, "flat"), topology.ChangeRestructured))
	configMap := getTopologyConfigMap(t, c)
	assertOwnedByTestCluster(t, configMap)
	assert.Contains(t, configMap.Data[consts.ConfigMapKeyTopologyYAML], "flat: true")
	first := renewedKey(t, c, jailedpayload.ReconfigureKeys{})
	assert.Equal(t, jailedpayload.ReconfigureKeys{Immediate: first, Deferred: first}, publishedKeys(t, c),
		"the first publish gives both keys")

	// The same content again writes nothing.
	require.NoError(t, config.publish(ctx, flatTopology(t, "flat"), topology.ChangeIdentical))
	assert.Equal(t, configMap.ResourceVersion, getTopologyConfigMap(t, c).ResourceVersion)
}

func Test_topologyConfig_publish_ChoosesKeysByChange(t *testing.T) {
	tests := []struct {
		name          string
		change        topology.Change
		wantImmediate bool
		wantDeferred  bool
	}{
		{name: "registered keeps both keys", change: topology.ChangeRegistered},
		{name: "reordered renews the deferred key", change: topology.ChangeReordered, wantDeferred: true},
		{name: "restructured renews the immediate key", change: topology.ChangeRestructured, wantImmediate: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			config, c := newTestTopologyConfig(t)
			require.NoError(t, config.publish(ctx, flatTopology(t, "flat"), topology.ChangeRestructured))
			before := publishedKeys(t, c)

			// The change is given, as Reconcile computes it; the content only has to differ.
			require.NoError(t, config.publish(ctx, flatTopology(t, "other"), tt.change))
			after := publishedKeys(t, c)
			renewed := renewedKey(t, c, before)

			wantKeys := before
			if tt.wantImmediate {
				wantKeys.Immediate = renewed
			}
			if tt.wantDeferred {
				wantKeys.Deferred = renewed
			}
			assert.Equal(t, wantKeys, after)
		})
	}
}

// A ConfigMap published before the keys existed gets both, even when the topology is unchanged.
func Test_topologyConfig_publish_AddsMissingKeys(t *testing.T) {
	ctx := context.Background()
	config, c := newTestTopologyConfig(t)
	require.NoError(t, config.publish(ctx, flatTopology(t, "flat"), topology.ChangeRestructured))
	configMap := getTopologyConfigMap(t, c)
	configMap.Annotations = nil
	require.NoError(t, c.Update(ctx, configMap))

	require.NoError(t, config.load(ctx))
	require.NoError(t, config.publish(ctx, flatTopology(t, "flat"), topology.ChangeIdentical))
	renewed := renewedKey(t, c, jailedpayload.ReconfigureKeys{})
	assert.Equal(t, jailedpayload.ReconfigureKeys{Immediate: renewed, Deferred: renewed}, publishedKeys(t, c))
}

// A renewed key never takes a value Slurm may already have recorded. A block that disappears, a
// reorder, and comes back with the same nodes, a restructure, publishes the content of the start
// again; its immediate key must still be new, or the block would never be loaded.
func Test_topologyConfig_publish_RenewedKeysNeverRepeat(t *testing.T) {
	tests := []struct {
		name    string
		away    topology.Change
		back    topology.Change
		renewed func(jailedpayload.ReconfigureKeys) string
	}{
		{
			name: "reorder away, restructure back", away: topology.ChangeReordered, back: topology.ChangeRestructured,
			renewed: func(k jailedpayload.ReconfigureKeys) string { return k.Immediate },
		},
		{
			name: "restructure away, reorder back", away: topology.ChangeRestructured, back: topology.ChangeReordered,
			renewed: func(k jailedpayload.ReconfigureKeys) string { return k.Deferred },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			config, c := newTestTopologyConfig(t)
			require.NoError(t, config.publish(ctx, flatTopology(t, "flat"), topology.ChangeRestructured))
			start := publishedKeys(t, c)
			require.NoError(t, config.publish(ctx, flatTopology(t, "other"), tt.away))
			away := publishedKeys(t, c)
			require.NoError(t, config.publish(ctx, flatTopology(t, "flat"), tt.back))
			back := publishedKeys(t, c)

			for _, earlier := range []string{start.Immediate, start.Deferred, away.Immediate, away.Deferred} {
				assert.NotEqual(t, earlier, tt.renewed(back))
			}
		})
	}
}

// The file and its keys are one write: when it fails nothing is stored, and the retry, which sees
// the same change, stores the same keys.
func Test_topologyConfig_publish_FailedWriteLosesNothing(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	failUpdates := true
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if _, ok := obj.(*corev1.ConfigMap); ok && failUpdates {
					return errors.New("the API server is unavailable")
				}
				return c.Update(ctx, obj, opts...)
			},
		}).
		Build()
	publish := func(name string, change topology.Change) error {
		config := newTopologyConfig(c, scheme, testCluster)
		require.NoError(t, config.load(ctx))
		return config.publish(ctx, flatTopology(t, name), change)
	}
	require.NoError(t, publish("flat", topology.ChangeRestructured))
	before := getTopologyConfigMap(t, c)

	require.ErrorContains(t, publish("other", topology.ChangeRestructured), "the API server is unavailable")
	assert.Equal(t, before, getTopologyConfigMap(t, c), "neither the file nor a key was stored")

	failUpdates = false
	require.NoError(t, publish("other", topology.ChangeRestructured))
	after := getTopologyConfigMap(t, c)
	assert.Equal(t, renewedKey(t, c, jailedpayload.ReconfigureKeysOf(before)), jailedpayload.ReconfigureKeysOf(after).Immediate,
		"the retry derives the key from what is published, as the failed attempt did")
	assert.Equal(t, jailedpayload.ReconfigureKeysOf(before).Deferred, jailedpayload.ReconfigureKeysOf(after).Deferred)
}

func Test_topologyConfig_ensureJailedConfig_Basic(t *testing.T) {
	ctx := context.Background()
	config, c := newTestTopologyConfig(t)

	require.NoError(t, config.ensureJailedConfig(ctx))
	jailedConfig := getJailedConfig(t, c)
	assertOwnedByTestCluster(t, jailedConfig)
	assert.Equal(t, consts.LabelJailedAggregationCommonValue, jailedConfig.Labels[consts.LabelJailedAggregationKey])
	assert.Equal(t, testCluster.Name, jailedConfig.Labels[consts.LabelInstanceKey])
	assert.Equal(t, testTopologyConfigKey.Name, jailedConfig.Spec.ConfigMap.Name)
	assert.Equal(t, []corev1.KeyToPath{{Key: consts.ConfigMapKeyTopologyYAML, Path: "/etc/slurm/topology.yaml"}}, jailedConfig.Spec.Items)
	assert.Empty(t, jailedConfig.Annotations)

	// The deferral state an older operator kept in annotations is dropped.
	jailedConfig.Annotations = map[string]string{
		"topology.slurm.nebius.ai/last-reconfigure":     "2026-11-01T00:00:00Z",
		"topology.slurm.nebius.ai/deferred-since":       "2026-11-01T00:00:00Z",
		"topology.slurm.nebius.ai/deferred-last-change": "2026-11-01T00:00:00Z",
		"kept": "yes",
	}
	require.NoError(t, c.Update(ctx, jailedConfig))
	require.NoError(t, config.ensureJailedConfig(ctx))
	jailedConfig = getJailedConfig(t, c)
	assert.Equal(t, map[string]string{"kept": "yes"}, jailedConfig.Annotations)

	// An up-to-date JailedConfig is left alone.
	require.NoError(t, config.ensureJailedConfig(ctx))
	assert.Equal(t, jailedConfig.ResourceVersion, getJailedConfig(t, c).ResourceVersion)

	// A drifted spec is restored.
	jailedConfig.Spec.Items = nil
	require.NoError(t, c.Update(ctx, jailedConfig))
	require.NoError(t, config.ensureJailedConfig(ctx))
	assert.Len(t, getJailedConfig(t, c).Spec.Items, 1)
}

// Test_topologyConfig_currentTopology_RoundTrip pins that a published topology reads back as
// identical: a difference would publish on every pass.
func Test_topologyConfig_currentTopology_RoundTrip(t *testing.T) {
	ctx := context.Background()
	path := func(names ...string) topology.NetworkPath {
		var segments []topology.NetworkPathSegment
		for tier, name := range names {
			segments = append(segments, topology.NetworkPathSegment{Tier: uint(tier), Name: name})
		}
		p, err := topology.NewNetworkPath(segments...)
		require.NoError(t, err)
		return p
	}
	spec := func(name, kind string, clusterDefault bool, blockSizes []int, nodeSets ...string) topology.Spec {
		s, err := topology.NewSpec(name, kind, clusterDefault, blockSizes, nodeSets)
		require.NoError(t, err)
		return s
	}
	nodeSet := func(name string, size uint, fabric string, paths map[string]topology.NetworkPath) topology.NodeSet {
		ns, err := topology.NewNodeSet(name, size, fabric, paths)
		require.NoError(t, err)
		return ns
	}

	tests := []struct {
		name     string
		specs    []topology.Spec
		nodeSets []topology.NodeSet
	}{
		{
			name: "flat, tree with a down node and block topologies",
			specs: []topology.Spec{
				spec("flat", "flat", false, nil, "cpu"),
				spec("tree", "tree", true, nil, "worker", "worker-rack0"),
				spec("block", "block", false, []int{2}, "worker-rack0"),
			},
			nodeSets: []topology.NodeSet{
				nodeSet("cpu", 2, "", nil),
				nodeSet("worker", 4, "gpucluster-2a9e", map[string]topology.NetworkPath{
					"worker-0": path("t0-77c1e0", "t1-4b9f3a"),
					"worker-1": path("t0-77c1e0", "t1-4b9f3a"),
					"worker-2": path("t0-b4d2f0", "t1-4b9f3a"),
				}),
				nodeSet("worker-rack0", 2, "gpucluster-1f0c", map[string]topology.NetworkPath{
					"worker-rack0-0": path("t0-a3f0b9", "t1-1c7d4e"),
					"worker-rack0-1": path("t0-a3f0b9", "t1-1c7d4e"),
				}),
			},
		},
		{
			name: "tree and block placeholders",
			specs: []topology.Spec{
				spec("tree", "tree", true, nil, "worker-rack0"),
				spec("block", "block", false, []int{2}, "worker-rack0"),
			},
			nodeSets: []topology.NodeSet{nodeSet("worker-rack0", 0, "gpucluster-1f0c", nil)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			topo, err := topology.NewMultiTopology(tt.specs, tt.nodeSets)
			require.NoError(t, err)

			config, _ := newTestTopologyConfig(t)
			require.NoError(t, config.publish(ctx, topo, topology.ChangeRestructured))
			require.NoError(t, config.load(ctx))
			current, err := config.currentTopology()
			require.NoError(t, err)
			assert.Equal(t, topology.ChangeIdentical, topo.ChangeFrom(&current))
		})
	}
}
