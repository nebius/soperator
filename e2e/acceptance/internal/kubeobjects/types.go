package kubeobjects

import (
	"encoding/json"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	SlurmClusterPhaseAvailable = "Available"

	SlurmClusterConditionCommonAvailable            = "CommonAvailable"
	SlurmClusterConditionControllersAvailable       = "ControllersAvailable"
	SlurmClusterConditionLoginAvailable             = "LoginAvailable"
	SlurmClusterConditionAccountingAvailable        = "AccountingAvailable"
	SlurmClusterConditionSConfigControllerAvailable = "SConfigControllerAvailable"

	NodeSetPhaseReady = "Ready"

	NodeSetUpdateStrategySlurmAwareRollingUpdate = "slurmAwareRollingUpdate"

	ActiveCheckTypeK8sJob   = "k8sJob"
	ActiveCheckTypeSlurmJob = "slurmJob"

	ActiveCheckK8sJobStatusComplete = "Complete"
	ActiveCheckK8sJobStatusFailed   = "Failed"

	ActiveCheckSlurmRunStatusComplete  = "Complete"
	ActiveCheckSlurmRunStatusFailed    = "Failed"
	ActiveCheckSlurmRunStatusCancelled = "Cancelled"
	ActiveCheckSlurmRunStatusError     = "Error"
	ActiveCheckSlurmRunStatusSkipped   = "Skipped"
)

type ObjectMeta struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace"`
	Generation  int64             `json:"generation"`
	Annotations map[string]string `json:"annotations"`
}

type SlurmClusterList struct {
	Items []SlurmCluster `json:"items"`
}

type SlurmCluster struct {
	Metadata ObjectMeta         `json:"metadata"`
	Spec     SlurmClusterSpec   `json:"spec"`
	Status   SlurmClusterStatus `json:"status"`
}

type SlurmClusterSpec struct {
	VolumeSources          []corev1.Volume              `json:"volumeSources"`
	Topology               *SlurmClusterTopology        `json:"topology"`
	PartitionConfiguration PartitionConfiguration       `json:"partitionConfiguration"`
	SlurmNodes             SlurmClusterNodes            `json:"slurmNodes"`
	PopulateJail           SlurmClusterPopulateJail     `json:"populateJail"`
	CustomSlurmConfig      *string                      `json:"customSlurmConfig"`
	PAMSlurmAdopt          SlurmClusterPAMAdopt         `json:"pamSlurmAdopt"`
	NamespaceConfig        *SlurmClusterNamespaceConfig `json:"namespaceConfig"`
}

type SlurmClusterPopulateJail struct {
	Image string `json:"image"`
}

type SlurmClusterNodes struct {
	Accounting SlurmClusterAccounting `json:"accounting"`
	Login      SlurmClusterLogin      `json:"login"`
	Controller SSSDConfig             `json:"controller"`
}

type SSSDConfig struct {
	SSSD                       *struct{} `json:"sssd"`
	SSSDConfSecretRefName      string    `json:"sssdConfSecretRefName"`
	SSSDLdapCAConfigMapRefName string    `json:"sssdLdapCAConfigMapRefName"`
}

type SlurmClusterAccounting struct {
	Enabled bool `json:"enabled"`
}

type SlurmClusterLogin struct {
	SSSDConfig
	Size           int32           `json:"size"`
	UserIsolation  json.RawMessage `json:"userIsolation"`
	Autoscaling    json.RawMessage `json:"autoscaling"`
	UpdateStrategy string          `json:"updateStrategy"`
	UpdatePolicy   json.RawMessage `json:"updatePolicy"`
	Sshd           struct {
		Resources corev1.ResourceList `json:"resources"`
		CustomEnv []corev1.EnvVar     `json:"customEnv"`
	} `json:"sshd"`
	CustomInitContainers []corev1.Container       `json:"customInitContainers"`
	Docker               SlurmClusterLoginDocker  `json:"docker"`
	Volumes              SlurmClusterLoginVolumes `json:"volumes"`
}

type SlurmClusterLoginDocker struct {
	Enabled bool `json:"enabled"`
}

type SlurmClusterLoginVolumes struct {
	JailSubMounts []NodeVolumeMount `json:"jailSubMounts"`
}

type SlurmClusterPAMAdopt struct {
	Enabled      bool     `json:"enabled"`
	ExemptUsers  []string `json:"exemptUsers"`
	ExemptGroups []string `json:"exemptGroups"`
}

type SlurmClusterNamespaceConfig struct {
	Enabled      *bool                                    `json:"enabled"`
	ConfigMapRef *SlurmClusterNamespaceConfigMapReference `json:"configMapRef"`
}

type SlurmClusterNamespaceConfigMapReference struct {
	Name string `json:"name"`
}

type SlurmClusterTopology struct {
	Topologies []NamedTopology `json:"topologies"`
}

type NamedTopology struct {
	Name           string         `json:"name"`
	ClusterDefault *bool          `json:"clusterDefault"`
	Topo           TopologyPlugin `json:"topo"`
	NodeSetRefs    []string       `json:"nodeSetRefs"`
}

type TopologyPlugin struct {
	Type       string `json:"type"`
	BlockSizes []int  `json:"blockSizes"`
}

type PartitionConfiguration struct {
	ConfigType string      `json:"configType"`
	Partitions []Partition `json:"partitions"`
}

type Partition struct {
	Name        string `json:"name"`
	TopologyRef string `json:"topologyRef"`
}

type SlurmClusterStatus struct {
	Phase      *string            `json:"phase"`
	Conditions []metav1.Condition `json:"conditions"`
}

type LoginStatefulSet struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		Replicas       *int32 `json:"replicas"`
		UpdateStrategy struct {
			Type string `json:"type"`
		} `json:"updateStrategy"`
	} `json:"spec"`
	Status struct {
		Replicas             int32  `json:"replicas"`
		ReadyReplicas        int32  `json:"readyReplicas"`
		ObservedGeneration   int64  `json:"observedGeneration"`
		UpdateRevision       string `json:"updateRevision"`
		CurrentRevision      string `json:"currentRevision"`
		UpdatedReadyReplicas int32  `json:"updatedReadyReplicas"`
	} `json:"status"`
}

type LoginStatefulSetList struct {
	Items []LoginStatefulSet `json:"items"`
}

type NodeSetList struct {
	Items []NodeSet `json:"items"`
}

type NodeSet struct {
	Metadata ObjectMeta    `json:"metadata"`
	Spec     NodeSetSpec   `json:"spec"`
	Status   NodeSetStatus `json:"status"`
}

type NodeSetSpec struct {
	SSSDConfig
	ClusterName                 string              `json:"clusterName"`
	Replicas                    int32               `json:"replicas"`
	EphemeralNodes              *bool               `json:"ephemeralNodes"`
	InitialNumberEphemeralNodes int32               `json:"initialNumberEphemeralNodes"`
	NodeConfig                  NodeSetNodeConfig   `json:"nodeConfig"`
	GPU                         NodeSetGPUSpec      `json:"gpu"`
	Docker                      NodeSetDockerSpec   `json:"docker"`
	Slurmd                      NodeSetSlurmd       `json:"slurmd"`
	UpdateStrategy              string              `json:"updateStrategy"`
	MaxUnavailable              *intstr.IntOrString `json:"maxUnavailable"`
	WorkerAnnotations           map[string]string   `json:"workerAnnotations"`
}

type NodeSetSlurmd struct {
	Resources corev1.ResourceList `json:"resources"`
	Volumes   NodeSetVolumes      `json:"volumes"`
}

type NodeSetVolumes struct {
	JailSubMounts []NodeVolumeMount `json:"jailSubMounts"`
}

type NodeVolumeMount struct {
	Name                    string               `json:"name"`
	VolumeSourceName        string               `json:"volumeSourceName"`
	MountPath               string               `json:"mountPath"`
	ReadOnly                bool                 `json:"readOnly"`
	VolumeSource            *corev1.VolumeSource `json:"volumeSource"`
	VolumeClaimTemplateSpec *json.RawMessage     `json:"volumeClaimTemplateSpec"`
}

type NodeSetNodeConfig struct {
	// AutoResume is on when unset: Soperator renders AutoResume=Off only for an explicit false.
	AutoResume *bool `json:"autoResume"`
	// AutoSuspendSeconds is the NodeSet's own SuspendTime; unset leaves the partition or global one.
	AutoSuspendSeconds *int32 `json:"autoSuspendSeconds"`
}

type NodeSetGPUSpec struct {
	Enabled bool `json:"enabled"`
}

type NodeSetDockerSpec struct {
	Enabled *bool `json:"enabled"`
}

type NodeSetStatus struct {
	Phase      string             `json:"phase"`
	Replicas   int32              `json:"replicas"`
	Conditions []metav1.Condition `json:"conditions"`
	// AppliedPowerState identifies the NodeSetPowerState generation that the PowerStateReady condition describes.
	AppliedPowerState *NodeSetAppliedPowerState `json:"appliedPowerState"`
}

type NodeSetAppliedPowerState struct {
	Generation  int64   `json:"generation"`
	ActiveNodes []int32 `json:"activeNodes"`
}

type NodeSetPowerState struct {
	Metadata ObjectMeta            `json:"metadata"`
	Spec     NodeSetPowerStateSpec `json:"spec"`
}

type NodeSetPowerStateSpec struct {
	ActiveNodes []int32 `json:"activeNodes"`
}

type KruiseStatefulSet struct {
	Metadata ObjectMeta            `json:"metadata"`
	Spec     KruiseStatefulSetSpec `json:"spec"`
	Status   struct {
		ObservedGeneration int64  `json:"observedGeneration"`
		UpdateRevision     string `json:"updateRevision"`
	} `json:"status"`
}

type KruiseStatefulSetSpec struct {
	Replicas        *int32            `json:"replicas"`
	ReserveOrdinals []json.RawMessage `json:"reserveOrdinals"`
	Template        struct {
		Metadata ObjectMeta `json:"metadata"`
	} `json:"template"`
	VolumeClaimTemplates []struct {
		Metadata ObjectMeta `json:"metadata"`
	} `json:"volumeClaimTemplates"`
	PersistentVolumeClaimRetentionPolicy *struct {
		WhenScaled string `json:"whenScaled"`
	} `json:"persistentVolumeClaimRetentionPolicy"`
}

type ActiveCheckList struct {
	Items []ActiveCheck `json:"items"`
}

type ActiveCheck struct {
	Metadata ObjectMeta        `json:"metadata"`
	Spec     ActiveCheckSpec   `json:"spec"`
	Status   ActiveCheckStatus `json:"status"`
}

type ActiveCheckSpec struct {
	RunAfterCreation *bool  `json:"runAfterCreation"`
	CheckType        string `json:"checkType"`
}

type ActiveCheckStatus struct {
	K8sJobsStatus   ActiveCheckK8sJobsStatus   `json:"k8sJobsStatus"`
	SlurmJobsStatus ActiveCheckSlurmJobsStatus `json:"slurmJobsStatus"`
}

type ActiveCheckK8sJobsStatus struct {
	LastJobName   string `json:"lastJobName"`
	LastJobStatus string `json:"lastJobStatus"`
}

type ActiveCheckSlurmJobsStatus struct {
	LastRunID                  string   `json:"lastRunId"`
	LastRunStatus              string   `json:"lastRunStatus"`
	LastRunFailJobsAndReasons  []any    `json:"lastRunFailJobsAndReasons"`
	LastRunErrorJobsAndReasons []any    `json:"lastRunErrorJobsAndReasons"`
	LastRunCancelledJobs       []string `json:"lastRunCancelledJobs"`
}

type JailedConfig struct {
	Metadata ObjectMeta         `json:"metadata"`
	Spec     JailedConfigSpec   `json:"spec"`
	Status   JailedConfigStatus `json:"status"`
}

type JailedConfigSpec struct {
	// UpdateActions exists before Soperator 6.0.0 only.
	UpdateActions []string `json:"updateActions"`
}

// JailedConfigReconfigured holds the reconfigure keys Slurm last re-read the files with.
type JailedConfigReconfigured struct {
	ImmediateKey string `json:"immediateKey"`
	DeferredKey  string `json:"deferredKey"`
}

// ConfigMap is the part of a ConfigMap the scenarios read besides its data.
type ConfigMap struct {
	Metadata ObjectMeta `json:"metadata"`
}

type JailedConfigStatus struct {
	AppliedHash  string                    `json:"appliedHash"`
	Reconfigured *JailedConfigReconfigured `json:"reconfigured"`
	Conditions   []metav1.Condition        `json:"conditions"`
}
