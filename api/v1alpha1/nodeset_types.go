package v1alpha1

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"nebius.ai/slurm-operator/internal/consts"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.replicas,statuspath=.status.replicas,selectorpath=.status.labelSelector
// +kubebuilder:printcolumn:name="Status",type="string",JSONPath=".status.phase",description="The phase of NodeSet lifecycle."
// +kubebuilder:printcolumn:name="Desired",type="integer",JSONPath=".spec.replicas",description="The desired number of workers."
// +kubebuilder:printcolumn:name="Ready",type="integer",JSONPath=".status.replicas",description="The current number of workers being ready for some time."
// +kubebuilder:printcolumn:name="Ephemeral",type="boolean",JSONPath=".spec.ephemeralNodes",description="Whether the NodeSet uses ephemeral nodes."

// NodeSet is the Schema for the nodesets API
type NodeSet struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   NodeSetSpec   `json:"spec,omitempty"`
	Status NodeSetStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// NodeSetList contains a list of NodeSet
type NodeSetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []NodeSet `json:"items"`
}

// NodeSetStatus defines the observed state of SlurmCluster
type NodeSetStatus struct {
	// AppliedPowerState identifies the power state whose pods PowerStateReady describes.
	// Only the latest observation is retained; it is removed when ephemeral mode is disabled.
	AppliedPowerState *AppliedPowerState `json:"appliedPowerState,omitempty"`

	// Conditions represent the observations of a NodeSet's current state.
	// Known types are: ConditionNodeSetConfigUpdated, ConditionNodeSetConfigDynamicUpdated, ConditionNodeSetStatefulSetUpdated, ConditionNodeSetPodsReady, and ConditionNodeSetStatefulSetTerminated.
	//
	// +patchMergeKey=type
	// +patchStrategy=merge
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchMergeKey:"type" patchStrategy:"merge"`

	// Phase indicates the current phase of the NodeSet lifecycle.
	// Known values are: PhaseNodeSetPending, PhaseNodeSetConfiguring, PhaseNodeSetProvisioning, PhaseNodeSetReady, PhaseNodeSetDegraded, and PhaseNodeSetTerminating.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="Pending"
	Phase string `json:"phase,omitempty"`

	// Replicas is the number of Pods created by the StatefulSet controller and being in `Ready` state for some time.
	Replicas int32 `json:"replicas"`

	// LabelSelector is label selectors for query over pods that should match the replica count used by HPA.
	LabelSelector string `json:"labelSelector,omitempty"`

	// observedGeneration is the most recent generation observed for this StatefulSet. It corresponds to the
	// StatefulSet's generation, which is updated on mutation by the API Server.
	//
	// +kubebuilder:validation:Optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// AppliedPowerState identifies an observed NodeSetPowerState without retaining per-operation history.
type AppliedPowerState struct {
	UID        types.UID `json:"uid"`
	Generation int64     `json:"generation"`

	// ActiveNodes records the desired ordinals of this observed generation.
	// An empty list means all nodes are inactive; omission means the snapshot is unavailable.
	// +kubebuilder:validation:Optional
	// +listType=set
	ActiveNodes []int32 `json:"activeNodes"`
}

// SetCondition sets the given condition in the NodeSetStatus conditions slice.
// It initializes the conditions slice if it is nil.
// Returns true if the condition was added or updated, false otherwise.
func (s *NodeSetStatus) SetCondition(condition metav1.Condition) bool {
	if s.Conditions == nil {
		s.Conditions = make([]metav1.Condition, 0)
	}

	// We preserve the ObservedGeneration from the existing condition if it exists,
	// as we don't set it on our own and don't want it to trigger unnecessary updates.
	if existingCondition := meta.FindStatusCondition(s.Conditions, condition.Type); existingCondition != nil {
		condition.ObservedGeneration = existingCondition.ObservedGeneration
	}

	return meta.SetStatusCondition(&s.Conditions, condition)
}

const (
	KindNodeSet = "NodeSet"

	// ConditionNodeSetPowerReady reports whether all pods match the applied power state.
	ConditionNodeSetPowerReady = "PowerStateReady"

	// PhaseNodeSetPending is set when CR is created but not yet processed.
	PhaseNodeSetPending = "Pending"
	// PhaseNodeSetConfiguring is set when workers are being configured in `slurm.conf`.
	PhaseNodeSetConfiguring = "Configuring"
	// PhaseNodeSetProvisioning is set when worker pods are being provisioned.
	PhaseNodeSetProvisioning = "Provisioning"
	// PhaseNodeSetReady is set when worker pods are ready and configured in `slurm.conf`.
	PhaseNodeSetReady = "Ready"
	// PhaseNodeSetDegraded is set when any other condition has failed.
	PhaseNodeSetDegraded = "Degraded"
	// PhaseNodeSetTerminating is set when NodeSet is being deleted.
	PhaseNodeSetTerminating = "Terminating"

	// ConditionNodeSetConfigUpdated is set when `slurm.conf` is synced with NodeSetSpec.
	ConditionNodeSetConfigUpdated = "ConfigUpdated"
	// ConditionNodeSetConfigDynamicUpdated is set when node configs are updated with dynamic values.
	ConditionNodeSetConfigDynamicUpdated = "ConfigDynamicUpdated"
	// ConditionNodeSetStatefulSetUpdated is set when StatefulSet for NodeSet is updated.
	ConditionNodeSetStatefulSetUpdated = "StatefulSetUpdated"
	// ConditionNodeSetPodsReady is set when StatefulSet's pods are ready.
	ConditionNodeSetPodsReady = "PodsReady"
	// ConditionNodeSetStatefulSetTerminated is set when StatefulSet for NodeSet is terminated.
	ConditionNodeSetStatefulSetTerminated = "StatefulSetTerminated"
	// ConditionNodeSetEphemeralModeApplied indicates whether the last successfully reconciled mode was ephemeral.
	ConditionNodeSetEphemeralModeApplied = "EphemeralModeApplied"
	// ConditionNodeSetMountsIgnored is set when jail sub-mounts at /mnt/memory are not rendered, because Soperator
	// already mounts its memory-backed volume there.
	ConditionNodeSetMountsIgnored = "MountsIgnored"
)

// DefaultWorkerInitRandomDelaySeconds applies when NodeSetSpec.WorkerInitRandomDelaySeconds is unset.
// Must match the kubebuilder default of that field.
const DefaultWorkerInitRandomDelaySeconds int32 = 30

// NodeSetSpec defines the desired state of NodeSet
// +kubebuilder:validation:XValidation:rule="!has(self.maxUnavailable) || (type(self.maxUnavailable) == int ? (self.maxUnavailable >= 1 && self.maxUnavailable <= 500) : (self.maxUnavailable.matches('^[1-9][0-9]*%$') && int(self.maxUnavailable.find('^[0-9]+')) * self.replicas / 100 <= 500))",message="maxUnavailable must resolve to no more than 500 workers"
type NodeSetSpec struct {
	// ClusterName is the name of the SlurmCluster this NodeSet belongs to.
	// Must be in the same namespace as the NodeSet.
	//
	// +kubebuilder:validation:Optional
	ClusterName string `json:"clusterName,omitempty"`

	// Replicas specifies the number of worker nodes in the NodeSet.
	//
	// Defaults to 1 if not specified.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=1
	Replicas int32 `json:"replicas,omitempty"`

	// MaxUnavailable represents the maximum number of worker pods that can be unavailable during scaling and updates.
	// Value can be an absolute number (ex: 5) or a percentage of desired pods (ex: 10%).
	// Absolute number is calculated from percentage by rounding down.
	// It limits concurrent worker startup during scale-out and concurrent worker replacement during rolling updates,
	// preventing simultaneous slurmd registrations from overloading the Slurm controller.
	// MaxUnavailable can only be used with [k8s.io/api/apps/v1.ParallelPodManagement].
	// Defaults to 500.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=500
	MaxUnavailable *intstr.IntOrString `json:"maxUnavailable,omitempty"`

	// EphemeralNodes enables ephemeral node behavior for this NodeSet.
	// When true, nodes will use dynamic topology injection instead of the rendered topology.yaml.
	// Topology data is read from the topology-node-labels ConfigMap at runtime
	// and passed to slurmd via --conf "Topology=..." parameter.
	// This mode is designed for cloud/ephemeral worker nodes that may be dynamically
	// added or removed from the cluster.
	// When false, the NodeSet runs static workers. The static worker feature is deprecated
	// and will be removed.
	//
	// +kubebuilder:deprecation:warning="Static workers, when ephemeralNodes is false, are deprecated and will be removed together with the static worker feature"
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	EphemeralNodes *bool `json:"ephemeralNodes,omitempty"`

	// InitialNumberEphemeralNodes specifies the initial number of powered-up nodes
	// when the NodeSetPowerState is first created and EphemeralNodes is true.
	// Changing this value after the initial creation has no effect; use NodeSetPowerState
	// directly to scale active nodes up or down.
	// Defaults to 1.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=1
	InitialNumberEphemeralNodes int32 `json:"initialNumberEphemeralNodes,omitempty"`

	// EphemeralTopologyWaitTimeout specifies the maximum time (in seconds) to wait
	// for topology data to become available before starting slurmd.
	// Only used when EphemeralNodes is true.
	// Defaults to 180 seconds (3 minutes).
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=60
	// +kubebuilder:default=180
	EphemeralTopologyWaitTimeout int32 `json:"ephemeralTopologyWaitTimeout,omitempty"`

	// EnableHostUserNamespace controls if the pod containers can use the host user namespace.
	// Defaults to false.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	EnableHostUserNamespace bool `json:"enableHostUserNamespace,omitempty"`

	// WorkerInitRandomDelaySeconds is the upper bound (in seconds) of a random delay the
	// worker-init container sleeps before running its readiness checks. The actual delay is
	// picked uniformly from [0, WorkerInitRandomDelaySeconds]. It spreads slurmd registrations
	// across workers to avoid overloading the Slurm controller (thundering herd) when many
	// worker pods start at once, e.g. after a cluster-wide restart.
	// Set to 0 to disable the delay.
	// Defaults to 30.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=30
	WorkerInitRandomDelaySeconds *int32 `json:"workerInitRandomDelaySeconds,omitempty"`

	// Slurmd defines the Slurm worker daemon configuration.
	//
	// +kubebuilder:validation:Required
	Slurmd ContainerSlurmdSpec `json:"slurmd"`

	// Munge defines the Slurm munge configuration.
	//
	// +kubebuilder:validation:Required
	Munge ContainerMungeSpec `json:"munge"`

	// SSSD defines the SSSD sidecar configuration.
	//
	// +kubebuilder:validation:Optional
	SSSD *ContainerSSSDSpec `json:"sssd,omitempty"`

	// SSSDDebugLevel defines the SSSD debug verbosity level.
	// Lower values are suitable for production, higher values are intended for troubleshooting.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=0
	SSSDDebugLevel int32 `json:"sssdDebugLevel,omitempty"`

	// SSSDConfSecretRefName is the name of the Secret containing sssd.conf for worker and sssd sidecar containers.
	//
	// +kubebuilder:validation:Optional
	SSSDConfSecretRefName string `json:"sssdConfSecretRefName,omitempty"`

	// SSSDLdapCAConfigMapRefName is the name of the ConfigMap containing LDAP CA certificates for the sssd sidecar.
	//
	// +kubebuilder:validation:Optional
	SSSDLdapCAConfigMapRefName string `json:"sssdLdapCAConfigMapRefName,omitempty"`

	// NodeConfig provides possibility to define extra values set for Node in `slurm.conf`.
	NodeConfig NodeConfig `json:"nodeConfig,omitempty"`

	// AggregateSlurmNodeSets lists aggregate Slurm NodeSets the nodes of this NodeSet also belong to.
	// For each unique name across the NodeSets of the cluster, one more `NodeSet=` line is rendered in `slurm.conf`,
	// containing the nodes of every NodeSet listing that name. Partitions can reference such a name in nodeSetRefs,
	// e.g. "worker" for NodeSets "worker-rack0", "worker-rack1", ..., so scaling the aggregate doesn't require
	// changing the partition configuration.
	// A name matching the name of an existing NodeSet is ignored, as the NodeSet itself takes precedence.
	//
	// +kubebuilder:validation:Optional
	// +listType=set
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern="^[a-z0-9]([-a-z0-9]*[a-z0-9])?$"
	AggregateSlurmNodeSets []string `json:"aggregateSlurmNodeSets,omitempty"`

	// GPU defines the settings related to GPU support for Slurm workers.
	//
	// +kubebuilder:validation:Optional
	GPU GPUSpec `json:"gpu,omitempty"`

	// Docker defines the settings related to Docker support for Slurm workers.
	//
	// +kubebuilder:validation:Optional
	Docker DockerSpec `json:"docker,omitempty"`

	// Topology defines network-topology settings for this NodeSet.
	//
	// +kubebuilder:validation:Optional
	Topology NodeSetTopology `json:"topology,omitempty"`

	// ConfigMapRefSupervisord defines the config name of Supervisord for the slurmd container.
	// Specifying a custom name allows providing custom config for the Supervisord.
	// When Docker is enabled, the custom config must start both dockerd_entrypoint.sh and
	// docker_proxy_entrypoint.sh in worker mode.
	//
	// If omitted, the configuration bundled with the worker image will be used.
	//
	// +kubebuilder:validation:Optional
	ConfigMapRefSupervisord string `json:"configMapRefSupervisord,omitempty"`

	// ConfigMapRefSSHD defines the config name of Slurm SSHD.
	// Specifying a custom name allows providing custom config for the Slurm SSHD.
	//
	// If omitted, the default name and values of config will be used.
	//
	// +kubebuilder:validation:Optional
	ConfigMapRefSSHD string `json:"configMapRefSshd,omitempty"`

	// region Scheduling

	// NodeSelector defines the desired selector for the K8s nodes to place Slurm workers on
	//
	// NOTE: NodeSelector could not be set if Affinity is specified
	//
	// +kubebuilder:validation:Optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Affinity defines the desired affinity for the K8s nodes to place Slurm workers on
	// NOTE: Affinity could not be set if NodeSelector is specified
	//
	// +kubebuilder:validation:Optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// Tolerations define the desired tolerations for the K8s nodes to place Slurm workers on
	//
	// +kubebuilder:validation:Optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// PriorityClass defines the priority class for the Slurm worker pods
	//
	// +kubebuilder:validation:Optional
	PriorityClass string `json:"priorityClass,omitempty"`

	// WorkerAnnotations represent K8S annotations that should be added to the worker pods.
	//
	// +kubebuilder:validation:Optional
	WorkerAnnotations map[string]string `json:"workerAnnotations,omitempty"`

	// WorkerLabels represent K8S labels that should be added to the worker pods.
	//
	// +kubebuilder:validation:Optional
	WorkerLabels map[string]string `json:"workerLabels,omitempty"`

	// CustomInitContainers represent additional init containers which will be added to worker pods.
	//
	// +kubebuilder:validation:Optional
	CustomInitContainers []corev1.Container `json:"customInitContainers,omitempty"`

	// ImagePullSecrets is a list of secret names in the same namespace used for pulling worker pod images.
	//
	// +kubebuilder:validation:Optional
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// endregion Scheduling

	// UpdateStrategy controls how worker pods are updated. The rollingUpdate strategy delegates
	// updates to the advanced StatefulSet, while slurmAwareRollingUpdate coordinates each update
	// with Slurm before replacing the worker pod.
	//
	// +kubebuilder:validation:Enum=rollingUpdate;slurmAwareRollingUpdate
	// +kubebuilder:default="rollingUpdate"
	UpdateStrategy consts.UpdateStrategy `json:"updateStrategy"`
}

// ContainerSlurmdSpec defines the Slurm worker daemon configuration
type ContainerSlurmdSpec struct {
	// Image defines the image used for the Slurm worker container
	//
	// +kubebuilder:validation:Required
	Image Image `json:"image"`

	// CustomEnv defines additional environment variables that should be set in the container.
	//
	// +kubebuilder:validation:Optional
	CustomEnv []corev1.EnvVar `json:"customEnv,omitempty"`

	// Resources define the [corev1.ResourceList] for the `slurmd` container.
	// It includes both usual cpu, memory, etc., as well, as 3rd-party resource specifications.
	//
	// +kubebuilder:validation:Required
	Resources corev1.ResourceList `json:"resources"`

	// Volumes define the volume configurations for the Slurm worker container
	//
	// +kubebuilder:validation:Required
	Volumes WorkerVolumesSpec `json:"volumes"`

	// Port defines the port the container exposes
	//
	// +kubebuilder:default=6818
	// +kubebuilder:validation:Optional
	Port int32 `json:"port,omitempty"`

	// LivenessProbe defines the liveness probe for the slurmd container.
	//
	// +kubebuilder:validation:Optional
	LivenessProbe *corev1.Probe `json:"livenessProbe,omitempty"`

	// ReadinessProbe defines the readiness probe for the slurmd container.
	//
	// +kubebuilder:validation:Optional
	ReadinessProbe *corev1.Probe `json:"readinessProbe,omitempty"`

	// Security defines the security configuration for the container
	//
	// +kubebuilder:validation:Optional
	Security ContainerSecuritySpec `json:"security,omitempty"`
}

// ContainerMungeSpec defines the Slurm munge configuration
type ContainerMungeSpec struct {
	// Image defines the image used for the Slurm munge container
	//
	// +kubebuilder:validation:Required
	Image Image `json:"image"`

	// Resources define the [corev1.ResourceList] for the Slurm munge container.
	//
	// +kubebuilder:validation:Required
	Resources corev1.ResourceList `json:"resources,omitempty"`

	// LivenessProbe defines the liveness probe for the munge container.
	//
	// +kubebuilder:validation:Optional
	LivenessProbe *corev1.Probe `json:"livenessProbe,omitempty"`

	// ReadinessProbe defines the readiness probe for the munge container.
	//
	// +kubebuilder:validation:Optional
	ReadinessProbe *corev1.Probe `json:"readinessProbe,omitempty"`

	// Security defines the security configuration for the container
	//
	// +kubebuilder:validation:Optional
	Security ContainerSecuritySpec `json:"security,omitempty"`
}

// ContainerSSSDSpec defines the SSSD sidecar configuration.
type ContainerSSSDSpec struct {
	// Image defines the image used for the SSSD container
	//
	// +kubebuilder:validation:Required
	Image Image `json:"image"`

	// Resources define the [corev1.ResourceList] for the SSSD container.
	//
	// +kubebuilder:validation:Required
	Resources corev1.ResourceList `json:"resources,omitempty"`

	// LivenessProbe defines the liveness probe for the SSSD container.
	//
	// +kubebuilder:validation:Optional
	LivenessProbe *corev1.Probe `json:"livenessProbe,omitempty"`

	// ReadinessProbe defines the readiness probe for the SSSD container.
	//
	// +kubebuilder:validation:Optional
	ReadinessProbe *corev1.Probe `json:"readinessProbe,omitempty"`

	// Security defines the security configuration for the container
	//
	// +kubebuilder:validation:Optional
	Security ContainerSecuritySpec `json:"security,omitempty"`
}

// WorkerVolumesSpec defines the volumes for the Slurm worker container
type WorkerVolumesSpec struct {
	// Spool represents the spool data volume configuration
	//
	// +kubebuilder:validation:Required
	Spool corev1.VolumeSource `json:"spool"`

	// Jail represents the jail data volume configuration
	//
	// +kubebuilder:validation:Required
	Jail corev1.VolumeSource `json:"jail"`

	// JailSubMounts define the configuration of volume mounts within the jail volume
	//
	// +kubebuilder:validation:Optional
	JailSubMounts []NodeVolumeMount `json:"jailSubMounts,omitempty"`

	// CustomVolumeMounts define the configuration of volume mounts within the worker container
	//
	// +kubebuilder:validation:Optional
	CustomVolumeMounts []NodeVolumeMount `json:"customVolumeMounts,omitempty"`

	// PersistentVolumeClaimRetentionPolicy controls PVC retention for all
	// volumeClaimTemplateSpec volumes in this NodeSet.
	// This applies to all PVC templates in the StatefulSet, not per mount.
	// If omitted, both whenDeleted and whenScaled default to Delete.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default:={whenDeleted:Delete,whenScaled:Delete}
	PersistentVolumeClaimRetentionPolicy *PersistentVolumeClaimRetentionPolicy `json:"persistentVolumeClaimRetentionPolicy,omitempty"`
}

// PersistentVolumeClaimRetentionPolicy defines PVC retention behavior for
// StatefulSet PVC templates.
type PersistentVolumeClaimRetentionPolicy struct {
	// WhenDeleted controls what happens with PVC templates when the NodeSet is deleted.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=Retain;Delete
	// +kubebuilder:default=Delete
	WhenDeleted appsv1.PersistentVolumeClaimRetentionPolicyType `json:"whenDeleted,omitempty"`

	// WhenScaled controls what happens with PVC templates when the NodeSet is scaled down.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=Retain;Delete
	// +kubebuilder:default=Delete
	WhenScaled appsv1.PersistentVolumeClaimRetentionPolicyType `json:"whenScaled,omitempty"`
}

// NodeVolumeMount defines the configuration of volume mount
type NodeVolumeMount struct {
	// Name defines the name of the sub-mount
	//
	// +kubebuilder:validation:Required
	Name string `json:"name"`

	// MountPath defines the path where the sub-mount is mounted
	//
	// +kubebuilder:validation:Required
	MountPath string `json:"mountPath"`

	// SubPath defines a sub-path inside the referenced VolumeSource or VolumeClaimTemplateSpec instead of its root.
	// Corresponds to the [corev1.VolumeMount.SubPath] field.
	//
	// See: https://kubernetes.io/docs/concepts/storage/volumes/#using-subpath
	//
	// +kubebuilder:validation:Optional
	SubPath string `json:"subPath,omitempty"`

	// ReadOnly defines whether the mounting point should be read-only
	//
	// +kubebuilder:validation:Optional
	ReadOnly bool `json:"readOnly,omitempty"`

	// VolumeSource defines the volume source for the sub-mount
	//
	// +kubebuilder:validation:Optional
	VolumeSource *corev1.VolumeSource `json:"volumeSource,omitempty"`

	// VolumeClaimTemplateSpec defines the [corev1.PersistentVolumeClaim] template specification
	//
	// +kubebuilder:validation:Optional
	VolumeClaimTemplateSpec *corev1.PersistentVolumeClaimSpec `json:"volumeClaimTemplateSpec,omitempty"`
}

// NodeConfig represent values to be set for Nodes in `slurm.conf`.
//
// NOTE: `CPUs` and `RealMemory` fields will be taken from ContainerSlurmdSpec.Resources.
type NodeConfig struct {
	// Features defines the list of Slurm Node "Features" to filter nodes during job scheduling.
	//
	// +kubebuilder:validation:Optional
	Features []string `json:"features,omitempty"`

	// AutoResume controls whether Slurm automatically resumes the nodes.
	// Set to false to render AutoResume=Off in the NodeName configuration.
	// When true, the setting is omitted and Slurm uses its default AutoResume=On behavior.
	// Defaults to false.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	AutoResume *bool `json:"autoResume,omitempty"`

	// AutoSuspendSeconds is the idle time in seconds after which Slurm powers the nodes down.
	// It renders SuspendTime=<value> in the NodeName configuration, which takes precedence over
	// the partition-level and global SuspendTime values. 0 suspends the nodes as soon as they
	// become idle. When set, any SuspendTime in Static is dropped. When unset, the setting is
	// omitted, and a SuspendTime in Static, then the partition-level, then the global SuspendTime
	// applies. Only has an effect on ephemeral NodeSets: nodes of other NodeSets are listed in SuspendExcNodes.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=2147483647
	AutoSuspendSeconds *int32 `json:"autoSuspendSeconds,omitempty"`

	// Static provides a possibility to define extra values per Node (e.g. CPU topology).
	// This line will be provided to the config as is.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=""
	Static string `json:"static,omitempty"`

	// Dynamic provides a possibility to define "Extra" field of the corresponding Slurm node.
	// It can use any environment variables that are available in the slurmd container when it starts.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=""
	Dynamic string `json:"dynamic,omitempty"`

	// GRESConfig provides a possibility to define node-scoped settings in gres.conf.
	// Multiple lines can be passed. Each line will be prefixed with NodeName=<node-names-from-the-nodeset>.
	GRESConfig []string `json:"gresConfig,omitempty"`
}

// NodeSetTopology defines network-topology settings for the NodeSet.
type NodeSetTopology struct {
	// Fabric is the IB fabric this NodeSet belongs to. Its workers are grouped under a
	// per-fabric root switch (named after the fabric) so Slurm never schedules a job across
	// fabrics. Powered-down / unscheduled nodes are placed under "<fabric>.unknown".
	// Defaults to "root", which preserves the single-fabric behavior.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="root"
	Fabric string `json:"fabric,omitempty"`
}

// DockerSpec defines the settings related to Docker support
type DockerSpec struct {
	// Enabled indicates whether Docker is available on the Nodes of the NodeSet.
	// Docker requires dedicated image-storage disks for storing OCI data,
	// so it must be disabled on clusters deployed without them.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	Enabled *bool `json:"enabled,omitempty"`
}

// GPUSpec defines the settings related to GPU support
type GPUSpec struct {
	// Enabled indicates whether GPU support is enabled for the Nodes of the NodeSet.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled bool `json:"enabled,omitempty"`

	// Nvidia contains settings specific to Nvidia GPUs.
	//
	// +kubebuilder:validation:Optional
	Nvidia GPUVendorNvidiaSpec `json:"nvidia,omitempty"`
}

// GPUVendorNvidiaSpec defines settings specific to Nvidia GPUs.
type GPUVendorNvidiaSpec struct {
	// GDRCopyEnabled determines whether GDRCopy should be enabled for Nvidia GPUs.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	GDRCopyEnabled bool `json:"gdrCopyEnabled,omitempty"`
}

func init() {
	SchemeBuilder.Register(&NodeSet{}, &NodeSetList{})
}
