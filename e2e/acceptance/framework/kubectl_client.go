package framework

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	SoperatorNamespace       = "soperator"
	SoperatorSystemNamespace = "soperator-system"

	// LocalNVMeVolumeName names both the worker pod volume and
	// the NodeSet jail submount that expose node-local NVMe disks.
	LocalNVMeVolumeName = "local-nvme"
	// LocalDataVolumeName names the NodeSet jail submount of the node-local network disk.
	LocalDataVolumeName = "local-data"
)

type KubectlClient struct {
	exec Exec
	// Reservation discovery fails fast on permanent errors; other callers keep their retry policy.
	retryTransientOnly bool
}

type NodeSetInfo struct {
	Name          string
	Namespace     string
	Replicas      int
	ReadyReplicas int
	HasGPU        bool
	DockerEnabled bool
	// Ephemeral NodeSets power their workers up and down on demand.
	Ephemeral bool
	// AutoResume lets Slurm power up a powered-down worker for a job.
	AutoResume      bool
	Phase           string
	SlurmdResources corev1.ResourceList
	JailSubMounts   []JailSubMountInfo
}

type SlurmClusterInfo struct {
	Name                      string
	Namespace                 string
	PopulateJailImage         string
	AccountingEnabled         bool
	LoginDockerEnabled        bool
	LoginTailscaleEnabled     bool
	LoginJailSubMounts        []JailSubMountInfo
	PAMSlurmAdoptEnabled      bool
	PAMSlurmAdoptExemptUsers  []string
	PAMSlurmAdoptExemptGroups []string
	NamespaceConfigEnabled    bool
	NamespaceConfigMapName    string
	CustomSlurmConfig         *string
}

type JailSubMountInfo struct {
	Name                    string
	MountPath               string
	ReadOnly                bool
	UsesVolumeClaimTemplate bool
	VolumeSource            *corev1.VolumeSource
}

type WorkerPodInfo struct {
	SlurmNodeName      string
	PodName            string
	NodeSetName        string
	KubernetesNodeName string
	Ready              bool
	HasLocalNVMe       bool
}

func NewKubectlClient(exec Exec) *KubectlClient {
	return &KubectlClient{exec: exec}
}

func (c *KubectlClient) SlurmCluster(ctx context.Context, name string) (SlurmClusterInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return SlurmClusterInfo{}, fmt.Errorf("SlurmCluster name is empty")
	}

	var cluster kubeobjects.SlurmCluster
	if err := c.GetJSON(ctx, &cluster,
		"get", "slurmcluster", name, "-n", SoperatorNamespace, "-o", "json"); err != nil {
		return SlurmClusterInfo{}, fmt.Errorf("get SlurmCluster %s/%s: %w", SoperatorNamespace, name, err)
	}
	tailscaleEnabled := false
	for _, container := range cluster.Spec.SlurmNodes.Login.CustomInitContainers {
		if container.Name == "tailscale" {
			tailscaleEnabled = true
			break
		}
	}

	return SlurmClusterInfo{
		Name:                      cluster.Metadata.Name,
		Namespace:                 cluster.Metadata.Namespace,
		PopulateJailImage:         cluster.Spec.PopulateJail.Image,
		AccountingEnabled:         cluster.Spec.SlurmNodes.Accounting.Enabled,
		LoginDockerEnabled:        cluster.Spec.SlurmNodes.Login.Docker.Enabled,
		LoginTailscaleEnabled:     tailscaleEnabled,
		LoginJailSubMounts:        jailSubMountInfos(cluster.Spec.SlurmNodes.Login.Volumes.JailSubMounts),
		PAMSlurmAdoptEnabled:      cluster.Spec.PAMSlurmAdopt.Enabled,
		PAMSlurmAdoptExemptUsers:  cluster.Spec.PAMSlurmAdopt.ExemptUsers,
		PAMSlurmAdoptExemptGroups: cluster.Spec.PAMSlurmAdopt.ExemptGroups,
		NamespaceConfigEnabled:    namespaceConfigEnabled(cluster.Spec.NamespaceConfig),
		NamespaceConfigMapName:    namespaceConfigMapName(cluster.Spec.NamespaceConfig),
		CustomSlurmConfig:         cluster.Spec.CustomSlurmConfig,
	}, nil
}

// namespaceConfigEnabled treats an omitted setting as enabled, matching the SlurmCluster CRD default.
func namespaceConfigEnabled(config *kubeobjects.SlurmClusterNamespaceConfig) bool {
	return config == nil || config.Enabled == nil || *config.Enabled
}

func namespaceConfigMapName(config *kubeobjects.SlurmClusterNamespaceConfig) string {
	if config == nil || config.ConfigMapRef == nil {
		return ""
	}
	return config.ConfigMapRef.Name
}

func (c *KubectlClient) ReadyWorkloadPodName(ctx context.Context, clusterName, component string) (string, error) {
	clusterName = strings.TrimSpace(clusterName)
	if clusterName == "" {
		return "", fmt.Errorf("SlurmCluster name is empty")
	}
	component = strings.TrimSpace(component)
	if component == "" {
		return "", fmt.Errorf("workload component is empty")
	}

	selector := fmt.Sprintf(
		"app.kubernetes.io/instance=%s,app.kubernetes.io/component=%s",
		clusterName,
		component,
	)
	var pods corev1.PodList
	if err := c.GetJSON(ctx, &pods,
		"get", "pods", "-n", SoperatorNamespace, "-l", selector, "-o", "json"); err != nil {
		return "", fmt.Errorf("list %s pods for SlurmCluster %s: %w", component, clusterName, err)
	}

	var readyPods []string
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning && kubeobjects.PodReady(pod) {
			readyPods = append(readyPods, pod.Name)
		}
	}
	if len(readyPods) == 0 {
		return "", fmt.Errorf("no Ready %s pods found for SlurmCluster %s", component, clusterName)
	}

	sort.Strings(readyPods)
	return readyPods[0], nil
}

func (c *KubectlClient) PatchSlurmClusterCustomConfig(ctx context.Context, name string, value *string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("SlurmCluster name is empty")
	}

	patch, err := json.Marshal(map[string]any{
		"spec": map[string]any{
			"customSlurmConfig": value,
		},
	})
	if err != nil {
		return fmt.Errorf("marshal SlurmCluster custom config patch: %w", err)
	}

	if _, err := c.exec.Kubectl().RunWithDefaultRetry(ctx,
		"patch", "slurmcluster", name,
		"-n", SoperatorNamespace,
		"--type=merge", "-p", string(patch),
	); err != nil {
		return fmt.Errorf("patch SlurmCluster %s/%s custom config: %w", SoperatorNamespace, name, err)
	}
	return nil
}

func (c *KubectlClient) read(ctx context.Context, args ...string) (string, error) {
	if c.retryTransientOnly {
		return discoveryRead(ctx, func(ctx context.Context) (string, error) { return c.exec.Kubectl().Run(ctx, args...) })
	}
	return c.exec.Kubectl().RunWithDefaultRetry(ctx, args...)
}

func (c *KubectlClient) GetJSON(ctx context.Context, out any, args ...string) error {
	output, err := c.read(ctx, args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(output), out); err != nil {
		return fmt.Errorf("decode kubectl %s output: %w", strings.Join(args, " "), err)
	}
	return nil
}

// NodeIfPresent reads a node once, distinguishing absence from query or identity errors.
// Callers that expect eventual replacement own the polling and retry policy.
func (c *KubectlClient) NodeIfPresent(ctx context.Context, name string) (corev1.Node, bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return corev1.Node{}, false, fmt.Errorf("Kubernetes node name is empty")
	}
	output, err := c.exec.Kubectl().Run(ctx, "get", "node", name, "--ignore-not-found", "-o", "json")
	if err != nil {
		return corev1.Node{}, false, fmt.Errorf("read Kubernetes host %s: %w", name, err)
	}
	if strings.TrimSpace(output) == "" {
		return corev1.Node{}, false, nil
	}
	var node corev1.Node
	if err := json.Unmarshal([]byte(output), &node); err != nil {
		return corev1.Node{}, false, fmt.Errorf("decode Kubernetes host %s: %w", name, err)
	}
	if node.Name != name || node.UID == "" {
		return corev1.Node{}, false, fmt.Errorf("identify Kubernetes host %s: observed name=%s UID=%s", name, node.Name, node.UID)
	}
	return node, true, nil
}

// PodIfPresent reads a pod once, distinguishing absence from query errors.
// Callers that expect eventual replacement own the polling and retry policy.
func (c *KubectlClient) PodIfPresent(ctx context.Context, namespace, name string) (corev1.Pod, bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return corev1.Pod{}, false, fmt.Errorf("pod name is empty")
	}
	output, err := c.exec.Kubectl().Run(ctx, "get", "pod", name, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return corev1.Pod{}, false, fmt.Errorf("get pod %s/%s: %w", namespace, name, err)
	}
	if strings.TrimSpace(output) == "" {
		return corev1.Pod{}, false, nil
	}
	var pod corev1.Pod
	if err := json.Unmarshal([]byte(output), &pod); err != nil {
		return corev1.Pod{}, false, fmt.Errorf("decode pod %s/%s: %w", namespace, name, err)
	}
	return pod, true, nil
}

// NodeEvents lists the events recorded for one Kubernetes node identity.
// Events outlive the node for the API server's event retention period,
// so a caller can inspect what happened to a node that has already been deleted.
// The UID keeps a replacement with the same name out.
func (c *KubectlClient) NodeEvents(ctx context.Context, name string, uid types.UID) ([]corev1.Event, error) {
	name = strings.TrimSpace(name)
	if name == "" || uid == "" {
		return nil, fmt.Errorf("Kubernetes node name and UID are required to list node events")
	}
	var list corev1.EventList
	if err := c.GetJSON(ctx, &list, "get", "events", "-n", metav1.NamespaceDefault,
		"--field-selector", fmt.Sprintf("involvedObject.kind=Node,involvedObject.name=%s,involvedObject.uid=%s", name, uid),
		"-o", "json"); err != nil {
		return nil, fmt.Errorf("list events of Kubernetes node %s: %w", name, err)
	}
	return list.Items, nil
}

func (c *KubectlClient) NodeSets(ctx context.Context, clusterName string) ([]NodeSetInfo, error) {
	var nodeSets kubeobjects.NodeSetList
	if err := c.GetJSON(ctx, &nodeSets, "get", "nodesets", "-n", SoperatorNamespace, "-o", "json"); err != nil {
		return nil, fmt.Errorf("list NodeSets: %w", err)
	}

	out := make([]NodeSetInfo, 0, len(nodeSets.Items))
	for _, nodeSet := range nodeSets.Items {
		// Some legacy Soperator NodeSets may leave spec.clusterName empty.
		if clusterName != "" && nodeSet.Spec.ClusterName != "" && nodeSet.Spec.ClusterName != clusterName {
			continue
		}
		out = append(out, NodeSetInfo{
			Name:            nodeSet.Metadata.Name,
			Namespace:       nodeSet.Metadata.Namespace,
			Replicas:        int(nodeSet.Spec.Replicas),
			ReadyReplicas:   int(nodeSet.Status.Replicas),
			HasGPU:          nodeSet.Spec.GPU.Enabled,
			DockerEnabled:   nodeSet.Spec.Docker.Enabled == nil || *nodeSet.Spec.Docker.Enabled,
			Ephemeral:       nodeSet.Spec.EphemeralNodes != nil && *nodeSet.Spec.EphemeralNodes,
			AutoResume:      nodeSet.Spec.NodeConfig.AutoResume == nil || *nodeSet.Spec.NodeConfig.AutoResume,
			Phase:           nodeSet.Status.Phase,
			SlurmdResources: nodeSet.Spec.Slurmd.Resources,
			JailSubMounts:   jailSubMountInfos(nodeSet.Spec.Slurmd.Volumes.JailSubMounts),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace == out[j].Namespace {
			return out[i].Name < out[j].Name
		}
		return out[i].Namespace < out[j].Namespace
	})
	return out, nil
}

func (c *KubectlClient) NodeSetWorkerPods(ctx context.Context, namespace, nodeSetName string) ([]corev1.Pod, error) {
	var pods corev1.PodList
	selector := "slurm.nebius.ai/nodeset=" + nodeSetName
	if err := c.GetJSON(ctx, &pods,
		"get", "pods", "-n", namespace, "-l", selector, "-o", "json"); err != nil {
		return nil, fmt.Errorf("list worker pods for NodeSet %s: %w", nodeSetName, err)
	}
	return pods.Items, nil
}

func (c *KubectlClient) WorkerPods(ctx context.Context) ([]WorkerPodInfo, error) {
	var pods corev1.PodList
	if err := c.GetJSON(ctx, &pods, "get", "pods", "-n", SoperatorNamespace, "-l", "slurm.nebius.ai/worker=true", "-o", "json"); err != nil {
		return nil, fmt.Errorf("list worker pods: %w", err)
	}

	seen := make(map[string]string, len(pods.Items))
	out := make([]WorkerPodInfo, 0, len(pods.Items))
	for _, pod := range pods.Items {
		slurmNodeName := strings.TrimSpace(pod.Spec.Hostname)
		if slurmNodeName == "" {
			return nil, fmt.Errorf("worker pod %s has empty spec.hostname", pod.Name)
		}
		if existing, ok := seen[slurmNodeName]; ok {
			return nil, fmt.Errorf("worker pods %s and %s both declare spec.hostname=%s", existing, pod.Name, slurmNodeName)
		}
		seen[slurmNodeName] = pod.Name

		out = append(out, workerPodInfo(pod))
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].SlurmNodeName < out[j].SlurmNodeName
	})
	return out, nil
}

// WorkerPodsForSlurmNodes reads the worker pods of the given Slurm nodes by name instead of listing every
// worker pod, which matters on large clusters.
// A worker pod is named after its Slurm node, which it also declares in spec.hostname.
// A node without a pod is left out of the result.
func (c *KubectlClient) WorkerPodsForSlurmNodes(ctx context.Context, slurmNodeNames []string) ([]WorkerPodInfo, error) {
	if len(slurmNodeNames) == 0 {
		return nil, nil
	}
	args := append([]string{"get", "pods", "-n", SoperatorNamespace, "--ignore-not-found", "-o", "json"}, slurmNodeNames...)
	output, err := c.read(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("get worker pods %s: %w", strings.Join(slurmNodeNames, ","), err)
	}
	pods, err := decodePods(output)
	if err != nil {
		return nil, fmt.Errorf("decode worker pods %s: %w", strings.Join(slurmNodeNames, ","), err)
	}

	out := make([]WorkerPodInfo, 0, len(pods))
	for _, pod := range pods {
		if strings.TrimSpace(pod.Spec.Hostname) != pod.Name {
			return nil, fmt.Errorf("worker pod %s declares spec.hostname=%q, expected the pod name", pod.Name, pod.Spec.Hostname)
		}
		out = append(out, workerPodInfo(pod))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].SlurmNodeName < out[j].SlurmNodeName
	})
	return out, nil
}

// decodePods reads what `kubectl get pods <names> -o json` prints: a Pod for one name, a List for several,
// and nothing when --ignore-not-found finds none.
func decodePods(output string) ([]corev1.Pod, error) {
	if strings.TrimSpace(output) == "" {
		return nil, nil
	}
	var podOrList struct {
		corev1.Pod
		Items []corev1.Pod `json:"items"`
	}
	if err := json.Unmarshal([]byte(output), &podOrList); err != nil {
		return nil, err
	}
	if podOrList.Kind != "Pod" {
		return podOrList.Items, nil
	}
	return []corev1.Pod{podOrList.Pod}, nil
}

func workerPodInfo(pod corev1.Pod) WorkerPodInfo {
	return WorkerPodInfo{
		SlurmNodeName:      strings.TrimSpace(pod.Spec.Hostname),
		PodName:            pod.Name,
		NodeSetName:        strings.TrimSpace(pod.Labels["slurm.nebius.ai/nodeset"]),
		KubernetesNodeName: pod.Spec.NodeName,
		Ready:              pod.DeletionTimestamp == nil && kubeobjects.PodReady(pod),
		HasLocalNVMe:       podHasVolume(pod, LocalNVMeVolumeName),
	}
}

func jailSubMountInfos(mounts []kubeobjects.NodeVolumeMount) []JailSubMountInfo {
	if len(mounts) == 0 {
		return nil
	}
	out := make([]JailSubMountInfo, 0, len(mounts))
	for _, mount := range mounts {
		out = append(out, JailSubMountInfo{
			Name:                    mount.Name,
			MountPath:               mount.MountPath,
			ReadOnly:                mount.ReadOnly,
			UsesVolumeClaimTemplate: mount.VolumeClaimTemplateSpec != nil,
			VolumeSource:            mount.VolumeSource,
		})
	}
	return out
}

func podHasVolume(pod corev1.Pod, name string) bool {
	for _, volume := range pod.Spec.Volumes {
		if volume.Name == name {
			return true
		}
	}
	return false
}

func (c *KubectlClient) WorkerPodForSlurmNode(ctx context.Context, slurmNodeName string) (WorkerPodInfo, error) {
	target := strings.TrimSpace(slurmNodeName)
	if target == "" {
		return WorkerPodInfo{}, fmt.Errorf("Slurm worker name is empty")
	}

	pods, err := c.WorkerPods(ctx)
	if err != nil {
		return WorkerPodInfo{}, err
	}
	for _, pod := range pods {
		if pod.SlurmNodeName == target {
			return pod, nil
		}
	}
	return WorkerPodInfo{}, fmt.Errorf("worker pod for Slurm node %q was not found", target)
}

func (c *KubectlClient) WorkerContainerEnvironmentVariable(
	ctx context.Context,
	pod WorkerPodInfo,
	containerName,
	variableName string,
) (string, error) {
	podName := strings.TrimSpace(pod.PodName)
	if podName == "" {
		return "", fmt.Errorf("worker pod name is empty")
	}
	containerName = strings.TrimSpace(containerName)
	if containerName == "" {
		return "", fmt.Errorf("container name is empty")
	}
	variableName = strings.TrimSpace(variableName)
	if variableName == "" {
		return "", fmt.Errorf("environment variable name is empty")
	}

	var workerPod corev1.Pod
	if err := c.GetJSON(ctx, &workerPod,
		"get", "pod", podName, "-n", SoperatorNamespace, "-o", "json"); err != nil {
		return "", fmt.Errorf("get worker pod %s/%s: %w", SoperatorNamespace, podName, err)
	}

	for _, container := range workerPod.Spec.Containers {
		if container.Name != containerName {
			continue
		}
		for _, variable := range container.Env {
			if variable.Name != variableName {
				continue
			}
			if variable.ValueFrom != nil {
				return "", fmt.Errorf(
					"resolve environment variable %s from container %s in worker pod %s: valueFrom is not supported",
					variableName,
					containerName,
					podName,
				)
			}
			return variable.Value, nil
		}
		return "", fmt.Errorf(
			"find environment variable %s in container %s of worker pod %s",
			variableName,
			containerName,
			podName,
		)
	}

	return "", fmt.Errorf("find container %s in worker pod %s", containerName, podName)
}
