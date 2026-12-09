package topologyconfcontroller

import (
	"context"
	"fmt"
	"path/filepath"

	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/controller/topologyconfcontroller/topology"
	"nebius.ai/slurm-operator/internal/render/common"
	renderutils "nebius.ai/slurm-operator/internal/render/utils"
	"nebius.ai/slurm-operator/internal/utils/jailedpayload"
	"nebius.ai/slurm-operator/internal/utils/resourcegetter"
)

// topologyConfig is a cluster's topology.yaml as published for the jail: the ConfigMap holding the
// file together with its reconfigure keys, and the JailedConfig that places the file.
type topologyConfig struct {
	client client.Client
	scheme *runtime.Scheme
	key    client.ObjectKey
	owner  *slurmv1.SlurmCluster
	// published is the ConfigMap as read, nil while nothing is published.
	published *corev1.ConfigMap
}

func newTopologyConfig(c client.Client, scheme *runtime.Scheme, cluster *slurmv1.SlurmCluster) *topologyConfig {
	namePrefix := resourcegetter.ResolvePodNamePrefix(cluster.Name, cluster.Spec.PodNamePrefix)
	return &topologyConfig{
		client: c,
		scheme: scheme,
		key: client.ObjectKey{
			Namespace: cluster.Namespace,
			Name:      resourcegetter.BuildPrefixedName(namePrefix, consts.ConfigMapNameTopologyConfig),
		},
		owner: cluster,
	}
}

// load reads the published ConfigMap.
func (c *topologyConfig) load(ctx context.Context) error {
	configMap := &corev1.ConfigMap{}
	err := c.client.Get(ctx, c.key, configMap)
	switch {
	case apierrors.IsNotFound(err):
		c.published = nil
	case err != nil:
		return fmt.Errorf("get ConfigMap %q: %w", c.key.Name, err)
	default:
		c.published = configMap
	}
	return nil
}

// currentTopology is the published topology, empty while nothing is published.
func (c *topologyConfig) currentTopology() (topology.MultiTopology, error) {
	if c.published == nil {
		return nil, nil
	}
	content, ok := c.published.Data[consts.ConfigMapKeyTopologyYAML]
	if !ok {
		return nil, nil
	}
	var current topology.MultiTopology
	if err := yaml.Unmarshal([]byte(content), &current); err != nil {
		return nil, fmt.Errorf("parse %s of ConfigMap %q: %w", consts.ConfigMapKeyTopologyYAML, c.key.Name, err)
	}
	return current, nil
}

// publish writes the topology and its reconfigure keys to the ConfigMap, which sconfigcontroller
// picks up on its own.
//
// The file and the keys go in one update of the ConfigMap that change was computed from. A key is
// therefore never stored without the content it was chosen for, and a failed or conflicting write
// leaves everything as it was: the retry sees the same change and chooses the same keys.
func (c *topologyConfig) publish(ctx context.Context, topo *topology.MultiTopology, change topology.Change) error {
	content, err := yaml.Marshal(topo)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", consts.ConfigMapKeyTopologyYAML, err)
	}
	rendered := common.WithManagedSlurmConfigWarning(renderutils.NewAsIsConfig(string(content))).Render()

	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: c.key.Name, Namespace: c.key.Namespace},
	}
	if c.published != nil {
		configMap = c.published.DeepCopy()
	}
	if err := controllerutil.SetControllerReference(c.owner, configMap, c.scheme); err != nil {
		return fmt.Errorf("set owner of ConfigMap %q: %w", c.key.Name, err)
	}
	configMap.Data = map[string]string{consts.ConfigMapKeyTopologyYAML: rendered}
	nextReconfigureKeys(jailedpayload.ReconfigureKeysOf(configMap), change, jailedpayload.ContentKey(configMap)).ApplyTo(configMap)

	if c.published == nil {
		if err := c.client.Create(ctx, configMap); err != nil {
			return fmt.Errorf("create ConfigMap %q: %w", c.key.Name, err)
		}
		c.published = configMap
		return nil
	}
	if equality.Semantic.DeepEqual(c.published, configMap) {
		return nil
	}
	if err := c.client.Update(ctx, configMap); err != nil {
		return fmt.Errorf("update ConfigMap %q: %w", c.key.Name, err)
	}
	c.published = configMap
	return nil
}

// nextReconfigureKeys chooses the reconfigure keys of the file being published.
//
// A key is renewed when the change needs slurmctld to re-read the file: the immediate key for a
// restructure, which nodes cannot register without, and the deferred key for a reorder, which only
// node ranks wait for. Any other change keeps both keys, so a reconfigure that is still owed stays
// owed and one that ran is not asked for again. A ConfigMap published before the keys existed gets
// both.
//
// A renewed key never repeats an earlier value. A key taken from the content alone would: a block
// that disappears and comes back with the same nodes would bring back the immediate key Slurm
// already has, and the block would not be loaded.
func nextReconfigureKeys(current jailedpayload.ReconfigureKeys, change topology.Change, contentKey string) jailedpayload.ReconfigureKeys {
	renewed := current.Next(contentKey)
	keys := current
	if keys.Immediate == "" || change == topology.ChangeRestructured {
		keys.Immediate = renewed
	}
	if keys.Deferred == "" || change == topology.ChangeReordered {
		keys.Deferred = renewed
	}
	return keys
}

// obsoleteAnnotations held the deferral state on the JailedConfig before sconfigcontroller took the
// quiet window over. Nothing reads them anymore.
var obsoleteAnnotations = []string{
	"topology.slurm.nebius.ai/deferred-since",
	"topology.slurm.nebius.ai/deferred-last-change",
	"topology.slurm.nebius.ai/last-reconfigure",
}

// ensureJailedConfig creates the JailedConfig that places the file into the jail, or restores its
// spec. The JailedConfig carries nothing about reconfigures: those follow the keys on the ConfigMap.
func (c *topologyConfig) ensureJailedConfig(ctx context.Context) error {
	jailedConfig := &v1alpha1.JailedConfig{
		ObjectMeta: metav1.ObjectMeta{Name: c.key.Name, Namespace: c.key.Namespace},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, c.client, jailedConfig, func() error {
		if jailedConfig.Labels == nil {
			jailedConfig.Labels = make(map[string]string, 2)
		}
		jailedConfig.Labels[consts.LabelJailedAggregationKey] = consts.LabelJailedAggregationCommonValue
		jailedConfig.Labels[consts.LabelInstanceKey] = c.owner.Name
		for _, annotation := range obsoleteAnnotations {
			delete(jailedConfig.Annotations, annotation)
		}
		jailedConfig.Spec = v1alpha1.JailedConfigSpec{
			ConfigMap: v1alpha1.ConfigMapReference{Name: c.key.Name},
			Items: []corev1.KeyToPath{{
				Key:  consts.ConfigMapKeyTopologyYAML,
				Path: filepath.Join("/etc/slurm/", consts.ConfigMapKeyTopologyYAML),
			}},
		}
		return controllerutil.SetControllerReference(c.owner, jailedConfig, c.scheme)
	})
	if err != nil {
		return fmt.Errorf("ensure JailedConfig %q: %w", c.key.Name, err)
	}
	return nil
}
