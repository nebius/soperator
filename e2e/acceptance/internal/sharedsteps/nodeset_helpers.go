package sharedsteps

import (
	"context"
	"fmt"
	"sort"

	corev1 "k8s.io/api/core/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

func listClusterNodeSets(
	ctx context.Context,
	kubectl *framework.KubectlClient,
	clusterName string,
) ([]kubeobjects.NodeSet, error) {
	var nodeSets kubeobjects.NodeSetList
	if err := kubectl.GetJSON(ctx, &nodeSets,
		"get", "nodesets", "-n", framework.SoperatorNamespace, "-o", "json",
	); err != nil {
		return nil, fmt.Errorf("list NodeSets: %w", err)
	}

	filtered := make([]kubeobjects.NodeSet, 0, len(nodeSets.Items))
	for _, nodeSet := range nodeSets.Items {
		if clusterName != "" && nodeSet.Spec.ClusterName != "" && nodeSet.Spec.ClusterName != clusterName {
			continue
		}
		filtered = append(filtered, nodeSet)
	}
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].Metadata.Namespace == filtered[j].Metadata.Namespace {
			return filtered[i].Metadata.Name < filtered[j].Metadata.Name
		}
		return filtered[i].Metadata.Namespace < filtered[j].Metadata.Namespace
	})
	return filtered, nil
}

// isEphemeralNodeSet reports whether the NodeSet runs in ephemeral mode. A NodeSet without the
// setting is static.
func isEphemeralNodeSet(nodeSet kubeobjects.NodeSet) bool {
	return nodeSet.Spec.EphemeralNodes != nil && *nodeSet.Spec.EphemeralNodes
}

// nodeSetAutoResume reports whether Slurm powers up a powered-down worker of the NodeSet for a job.
func nodeSetAutoResume(nodeSet kubeobjects.NodeSet) bool {
	return nodeSet.Spec.NodeConfig.AutoResume == nil || *nodeSet.Spec.NodeConfig.AutoResume
}

// isManualPowerNodeSet reports an ephemeral NodeSet whose workers change power state only on request:
// Slurm does not power them up for jobs, and the NodeSet does not set its own SuspendTime.
func isManualPowerNodeSet(nodeSet kubeobjects.NodeSet) bool {
	return isEphemeralNodeSet(nodeSet) && !nodeSetAutoResume(nodeSet) && nodeSet.Spec.NodeConfig.AutoSuspendSeconds == nil
}

// pickNodeSet returns the first NodeSet with workers that fits, so scenarios choose by what a NodeSet
// does rather than by its name. nodeSets come sorted from listClusterNodeSets.
func pickNodeSet(nodeSets []kubeobjects.NodeSet, fits func(kubeobjects.NodeSet) bool) (kubeobjects.NodeSet, bool) {
	for _, nodeSet := range nodeSets {
		if nodeSet.Spec.Replicas > 0 && fits(nodeSet) {
			return nodeSet, true
		}
	}
	return kubeobjects.NodeSet{}, false
}

// nodeSetWorkerNames names every worker of the NodeSet, powered up or not.
func nodeSetWorkerNames(nodeSet kubeobjects.NodeSet) []string {
	names := make([]string, 0, nodeSet.Spec.Replicas)
	for ordinal := range nodeSet.Spec.Replicas {
		names = append(names, fmt.Sprintf("%s-%d", nodeSet.Metadata.Name, ordinal))
	}
	return names
}

func getNodeSet(ctx context.Context, kubectl *framework.KubectlClient, namespace, name string) (kubeobjects.NodeSet, error) {
	var nodeSet kubeobjects.NodeSet
	if err := kubectl.GetJSON(ctx, &nodeSet, "get", "nodeset", name, "-n", namespace, "-o", "json"); err != nil {
		return kubeobjects.NodeSet{}, fmt.Errorf("get NodeSet %s: %w", name, err)
	}
	return nodeSet, nil
}

// nodeSetPodsBySlurmNode maps the existing worker pods of the NodeSet to their Slurm node names.
func nodeSetPodsBySlurmNode(ctx context.Context, kubectl *framework.KubectlClient, nodeSet kubeobjects.NodeSet) (map[string]corev1.Pod, error) {
	pods, err := nodeSetWorkerPods(ctx, kubectl, nodeSet)
	if err != nil {
		return nil, err
	}
	bySlurmNode := make(map[string]corev1.Pod, len(pods))
	for _, pod := range pods {
		name := pod.Spec.Hostname
		if name == "" {
			name = pod.Name
		}
		bySlurmNode[name] = pod
	}
	return bySlurmNode, nil
}

func activeNodeSetWorkerNames(ctx context.Context, kubectl *framework.KubectlClient, nodeSet kubeobjects.NodeSet) ([]string, error) {
	var active []int32
	if isEphemeralNodeSet(nodeSet) {
		var powerState kubeobjects.NodeSetPowerState
		if err := kubectl.GetJSON(ctx, &powerState, "get", "nodesetpowerstate", nodeSet.Metadata.Name,
			"-n", nodeSet.Metadata.Namespace, "-o", "json"); err != nil {
			return nil, fmt.Errorf("read active ordinals for NodeSet %s: %w", nodeSet.Metadata.Name, err)
		}
		active = powerState.Spec.ActiveNodes
	}
	return rolloutWorkerNames(nodeSet, active)
}

// nodeSetReadinessProblem explains why a NodeSet does not run its active workers, or returns "".
// activeCount is every replica of a static NodeSet and the powered-up workers of an ephemeral one.
func nodeSetReadinessProblem(nodeSet kubeobjects.NodeSet, activeCount int) string {
	if int(nodeSet.Status.Replicas) != activeCount || nodeSet.Status.Phase != kubeobjects.NodeSetPhaseReady {
		return fmt.Sprintf("phase=%s ready=%d/%d", nodeSet.Status.Phase, nodeSet.Status.Replicas, activeCount)
	}
	return ""
}

func nodeSetWorkerPods(
	ctx context.Context,
	kubectl *framework.KubectlClient,
	nodeSet kubeobjects.NodeSet,
) ([]corev1.Pod, error) {
	if nodeSet.Metadata.Name == "" {
		return nil, fmt.Errorf("list worker pods: NodeSet name is empty")
	}

	return kubectl.NodeSetWorkerPods(ctx, nodeSet.Metadata.Namespace, nodeSet.Metadata.Name)
}

func checkWorkerRollout(
	ctx context.Context,
	kubectl *framework.KubectlClient,
	slurm *framework.SlurmClient,
	clusterName string,
	checkTemplate func(kubeobjects.KruiseStatefulSet) error,
) error {
	nodeSets, err := listClusterNodeSets(ctx, kubectl, clusterName)
	if err != nil {
		return err
	}
	if len(nodeSets) == 0 {
		return fmt.Errorf("find NodeSets for cluster %s", clusterName)
	}
	var workers []string
	for _, nodeSet := range nodeSets {
		var sts kubeobjects.KruiseStatefulSet
		if err := kubectl.GetJSON(ctx, &sts, "get", kruiseStatefulSetResource, nodeSet.Metadata.Name,
			"-n", nodeSet.Metadata.Namespace, "-o", "json"); err != nil {
			return err
		}
		if err := checkTemplate(sts); err != nil {
			return err
		}
		revision := sts.Status.UpdateRevision
		if sts.Status.ObservedGeneration < sts.Metadata.Generation {
			return fmt.Errorf("wait for worker StatefulSet %s generation %d: observed=%d",
				sts.Metadata.Name, sts.Metadata.Generation, sts.Status.ObservedGeneration)
		}
		names, err := activeNodeSetWorkerNames(ctx, kubectl, nodeSet)
		if err != nil {
			return err
		}
		pods, err := nodeSetWorkerPods(ctx, kubectl, nodeSet)
		if err != nil {
			return err
		}
		if err := requireRolloutPodNames(names, pods); err != nil {
			return fmt.Errorf("verify NodeSet %s rollout: %w", nodeSet.Metadata.Name, err)
		}
		for _, pod := range pods {
			phase := pod.Labels["slurm.nebius.ai/worker-operation-phase"]
			podRevision := pod.Labels["controller-revision-hash"]
			ready := kubeobjects.PodReady(pod)
			if pod.DeletionTimestamp != nil || !ready || revision == "" || podRevision != revision || phase != "" {
				return fmt.Errorf("wait for worker pod %s revision=%q: current=%q ready=%t terminating=%t handoff=%q",
					pod.Name, revision, podRevision, ready, pod.DeletionTimestamp != nil, phase)
			}
		}
		workers = append(workers, names...)
	}
	nodes, err := slurm.NodeInfosNoRetries(ctx, workers)
	if err != nil {
		return err
	}
	for _, node := range nodes {
		if node.State == "" || !node.IsReadyForImmediateWork() || node.HasStateFlag("REBOOT_REQUESTED") || node.HasStateFlag("REBOOT_ISSUED") {
			return fmt.Errorf("wait for worker %s to recover in Slurm: state=%s reason=%q", node.Name, node.State, node.Reason)
		}
	}
	return nil
}
