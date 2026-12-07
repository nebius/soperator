package v1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"nebius.ai/slurm-operator/internal/consts"

	mariadbv1alpha1 "github.com/mariadb-operator/mariadb-operator/v25/api/v1alpha1"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
)

// PodNamePrefixMode controls whether pod workload names include the SlurmCluster name.
type PodNamePrefixMode string

const (
	// PodNamePrefixEnabled prefixes pod workload names with the SlurmCluster name.
	PodNamePrefixEnabled PodNamePrefixMode = "enabled"
	// PodNamePrefixDisabled keeps pod workload names unprefixed.
	PodNamePrefixDisabled PodNamePrefixMode = "disabled"
)

// SlurmClusterSpec defines the desired state of SlurmCluster
type SlurmClusterSpec struct {
	// CRVersion defines the version of the Operator the Custom Resource belongs to
	//
	// +kubebuilder:validation:Optional
	CRVersion string `json:"crVersion,omitempty"` // TODO backward compatibility

	// PodNamePrefix controls whether pod workload names are prefixed with the SlurmCluster name.
	// It applies to controller, accounting, login, REST, exporter, and sconfigcontroller workloads.
	// Disable it only when the namespace contains a single SlurmCluster, because unprefixed workload names can collide.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=enabled;disabled
	// +kubebuilder:default=disabled
	PodNamePrefix PodNamePrefixMode `json:"podNamePrefix,omitempty"`

	// Maintenance defines the maintenance window for the cluster.
	// It can have the following values:
	// - none: No maintenance is performed. The cluster operates normally.
	// - downscale: Scales down all components to 0.
	// - downscaleAndDeletePopulateJail: Scales down all components to 0 and deletes the kubernetes Kind Jobs populateJail.
	// - downscaleAndOverwritePopulateJail: Scales down all components to 0 and overwrite populateJail (same as overwrite=true).
	// - skipPopulateJail: Skips the execution of the populateJail job during maintenance.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=none;downscale;downscaleAndDeletePopulateJail;downscaleAndOverwritePopulateJail;skipPopulateJail
	// +kubebuilder:default="none"
	Maintenance *consts.MaintenanceMode `json:"maintenance,omitempty"`

	// PopulateJail defines the k8s Job that performs initial jail file system population
	//
	// +kubebuilder:validation:Required
	PopulateJail PopulateJail `json:"populateJail"`

	// K8sNodeFilters define the k8s node filters used in Slurm node specifications
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinItems=1
	K8sNodeFilters []K8sNodeFilter `json:"k8sNodeFilters"`

	// VolumeSources define the sources for the volumes
	//
	// +kubebuilder:validation:Optional
	VolumeSources []VolumeSource `json:"volumeSources,omitempty"`

	// Secrets define the [corev1.Secret] references needed for Slurm cluster operation
	//
	// +kubebuilder:validation:Required
	Secrets Secrets `json:"secrets"`

	// SlurmNodes define the desired state of Slurm nodes
	//
	// +kubebuilder:validation:Required
	SlurmNodes SlurmNodes `json:"slurmNodes"`

	// ExtraLabels are custom K8s labels added to every Pod and PVC created for this cluster,
	// including the Pods of its ActiveChecks. A key that collides with a label the operator
	// relies on (e.g. for a resource's selector) is ignored.
	//
	// +kubebuilder:validation:Optional
	ExtraLabels map[string]string `json:"extraLabels,omitempty"`

	// ExtraAnnotations are custom K8s annotations added to every Pod and PVC created for this cluster,
	// including the Pods of its ActiveChecks.
	//
	// +kubebuilder:validation:Optional
	ExtraAnnotations map[string]string `json:"extraAnnotations,omitempty"`

	// PartitionConfiguration define partition configuration of slurm worker nodes
	// https://slurm.schedmd.com/slurm.conf.html#SECTION_PARTITION-CONFIGURATION
	// +kubebuilder:validation:Optional
	PartitionConfiguration PartitionConfiguration `json:"partitionConfiguration,omitempty"`

	// SlurmConfig represents the Slurm configuration in slurm.conf. Not all options are supported.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={defMemPerNode: 0, defCpuPerGPU: 4, completeWait: 0, epilog: "", prolog: "", taskProlog: "", maxJobCount: 100000, minJobAge: 600, messageTimeout: 60}
	SlurmConfig SlurmConfig `json:"slurmConfig,omitempty"`

	// Topology contains topology-related parameters for Slurm.
	//
	// +kubebuilder:validation:Optional
	Topology *Topology `json:"topology,omitempty"`

	// CustomSlurmConfig represents the raw Slurm configuration from slurm.conf.
	// All options are provided as a raw string.
	// Soperator does not guarantee the validity of the raw configuration.
	// Raw config is merged with existing SlurmConfig values.
	//
	// +kubebuilder:validation:Optional
	CustomSlurmConfig *string `json:"customSlurmConfig,omitempty"`

	// CustomCgroupConfig represents the raw cgroup configuration from cgroup.conf.
	// All options are provided as a raw string.
	// Soperator does not guarantee the validity of the raw configuration.
	// Raw config is appended to the generated cgroup.conf content.
	// CgroupPlugin is managed by Soperator, which always uses cgroup/v2, so a CgroupPlugin line here is ignored.
	//
	// +kubebuilder:validation:Optional
	CustomCgroupConfig *string `json:"customCgroupConfig,omitempty"`

	// PAMSlurmAdopt controls whether SSH sessions on worker nodes must belong to a running Slurm job.
	// Eligible sessions are adopted into the job's external step and inherit its cgroup constraints.
	//
	// +kubebuilder:validation:Optional
	PAMSlurmAdopt *PAMSlurmAdopt `json:"pamSlurmAdopt,omitempty"`

	// NamespaceConfig controls Slurm job namespaces and the source of namespace.yaml.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={enabled: true}
	NamespaceConfig *NamespaceConfig `json:"namespaceConfig,omitempty"`

	// MPIConfig represents the PMIx configuration in mpi.conf. Not all options are supported.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={pmixEnv: "OMPI_MCA_btl_tcp_if_include=eth0"}
	MPIConfig MPIConfig `json:"mpiConfig,omitempty"`

	// PlugStackConfig represents the Plugin stack configurations in `plugstack.conf`.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={ pyxis: { required: true, useSquashfuse: false, importerPath: "/opt/slurm_scripts/pyxis_caching_importer.sh" }, ncclDebug: { required: false, enabled: false, logLevel: "INFO", outputToFile: true, outputToStdOut: false, outputDirectory: "/opt/soperator-outputs/local/nccl_logs" } }
	PlugStackConfig PlugStackConfig `json:"plugStackConfig,omitempty"`

	// SConfigController defines the desired state of controller that watches after configs
	//
	// +kubebuilder:validation:Optional
	SConfigController SConfigController `json:"sConfigController,omitempty"`

	// HealthCheckConfig defines Slurm health check configuration.
	//
	// +kubebuilder:validation:Optional
	HealthCheckConfig *HealthCheckConfig `json:"healthCheckConfig,omitempty"`
}

// PAMSlurmAdopt defines access and adoption policy for SSH sessions on worker nodes.
type PAMSlurmAdopt struct {
	// Enabled requires non-root SSH users to own a running job on the target worker.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled *bool `json:"enabled,omitempty"`

	// ExemptUsers lists non-root users that may SSH to workers without a running job. Their sessions
	// are not adopted into a job cgroup.
	//
	// +kubebuilder:validation:Optional
	ExemptUsers []string `json:"exemptUsers,omitempty"`

	// ExemptGroups lists groups whose members may SSH to workers without a running job. Their sessions
	// are not adopted into a job cgroup.
	//
	// +kubebuilder:validation:Optional
	ExemptGroups []string `json:"exemptGroups,omitempty"`
}

// NamespaceConfig configures the namespace/linux plugin on worker nodes.
type NamespaceConfig struct {
	// Enabled enables Slurm job namespaces. Without ConfigMapRef, the operator generates
	// namespace.yaml with per-job tmpfs mounts at /tmp, /dev/shm and /mnt/memory.
	// Disabling namespaces takes precedence over ConfigMapRef.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	Enabled *bool `json:"enabled,omitempty"`

	// ConfigMapRef supplies namespace.yaml instead of the generated configuration.
	// The ConfigMap must be in the SlurmCluster namespace and contain the namespace.yaml key.
	//
	// +kubebuilder:validation:Optional
	ConfigMapRef *NamespaceConfigMapReference `json:"configMapRef,omitempty"`
}

// NamespaceConfigMapReference identifies a ConfigMap containing namespace.yaml.
type NamespaceConfigMapReference struct {
	// Name is the name of the ConfigMap in the SlurmCluster namespace.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// SlurmConfig represents the Slurm configuration in slurm.conf
type SlurmConfig struct {
	// Default real memory size available per allocated node in mebibytes.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=0
	DefMemPerNode *int32 `json:"defMemPerNode,omitempty"`
	// Default count of CPUs allocated per allocated GPU
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=4
	DefCpuPerGPU *int32 `json:"defCpuPerGPU,omitempty"`
	// The time to wait, in seconds, when any job is in the COMPLETING state before any additional jobs are scheduled.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=0
	CompleteWait *int32 `json:"completeWait,omitempty"`
	// Defines specific file to run the epilog when job ends. Default value is no epilog
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=""
	Epilog *string `json:"epilog,omitempty"`
	// Defines specific file to run the prolog when job starts. Default value is no prolog
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=""
	Prolog *string `json:"prolog,omitempty"`
	// Defines specific file to run the task prolog when job starts. Default value is no task prolog
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=""
	TaskProlog *string `json:"taskProlog,omitempty"`
	// Additional parameters for the task plugin
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=""
	TaskPluginParam *string `json:"taskPluginParam,omitempty"`
	// Maximum number of jobs tracked in controller memory, including unfinished and retained completed jobs.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=100000
	MaxJobCount *int32 `json:"maxJobCount,omitempty"`
	// Minimum time in seconds to retain completed jobs in controller memory. Zero disables purging.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=600
	MinJobAge *int32 `json:"minJobAge,omitempty"`
	// MessageTimeout specifies the permitted time for a round-trip communication to complete in seconds.
	// See https://slurm.schedmd.com/slurm.conf.html#OPT_MessageTimeout.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=60
	MessageTimeout *int32 `json:"messageTimeout,omitempty"`
	// TopologyParam is list of comma-separated options identifying network topology options.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="BlockAsNodeRank,SwitchAsNodeRank"
	TopologyParam string `json:"topologyParam,omitempty"`
	// SuspendTime is the idle time in seconds after which ephemeral (CLOUD) nodes become eligible
	// for automatic power down. The default is a large finite value so Slurm power-save remains
	// enabled; with INFINITE/-1 and no partition-level finite SuspendTime, Slurm disables
	// power-save and scontrol power down cannot trigger SuspendProgram.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=1000000000
	SuspendTime *int32 `json:"suspendTime,omitempty"`

	// ResumeTimeout is the number of seconds Slurm waits for an ephemeral (CLOUD) node to become
	// available after a resume request. When it expires before slurmd registers, Slurm marks the
	// node DOWN and calls ResumeFailProgram, which powers the node back down: the ordinal is
	// removed from NodeSetPowerState.spec.activeNodes and its worker pod is deleted. Raise it
	// above the time a worker pod needs to become Ready, otherwise pods are torn down and
	// recreated while jobs are requeued.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=1800
	ResumeTimeout *int32 `json:"resumeTimeout,omitempty"`

	// SuspendTimeout is the number of seconds allowed for ephemeral nodes to shut down.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=90
	SuspendTimeout *int32 `json:"suspendTimeout,omitempty"`
}

// Topology contains topology-related parameters for Slurm.
type Topology struct {
	// Topologies defines the named network topologies rendered into topology.yaml, letting a
	// cluster describe heterogeneous fabrics (e.g. InfiniBand GPU NodeSets next to Ethernet-only
	// CPU ones) separately instead of squeezing them into one flat topology.
	// See https://slurm.schedmd.com/topology.html#multi_topo.
	//
	// A cluster that declares none gets no topology config at all.
	//
	// Names must be unique: duplicates would emit the same topology twice and slurmctld rejects the
	// whole file. The map list type has the API server enforce that.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=name
	Topologies []NamedTopology `json:"topologies,omitempty"`
}

// NamedTopology defines one entry of topology.yaml: a named topology, the plugin that backs it,
// and the NodeSets whose Slurm nodes it covers.
type NamedTopology struct {
	// Name identifies the topology and must be unique across Topologies. It is rendered as the
	// "topology" attribute of the entry in topology.yaml, and is how anything referring to this
	// topology names it.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// ClusterDefault marks the topology used by partitions that don't set TopologyRef, and by
	// cluster-wide operations not tied to a partition.
	//
	// Exactly one topology always ends up as the default: Slurm uses the first entry of
	// topology.yaml for those operations no matter what, so when no topology requests it the
	// operator promotes the first one rather than leave the choice to file order. Setting this to
	// false everywhere therefore does not produce a cluster without a default.
	//
	// +kubebuilder:validation:Optional
	ClusterDefault *bool `json:"clusterDefault,omitempty"`

	// Topo selects the topology plugin and carries its plugin-specific parameters.
	//
	// +kubebuilder:validation:Required
	Topo TopologyPlugin `json:"topo"`

	// NodeSetRefs lists the NodeSets whose Slurm nodes belong to this topology. Each value must
	// correspond to a NodeSet.Metadata.Name, to one of the NodeSet.Spec.AggregateSlurmNodeSets
	// covering every NodeSet listing it, or be the special value "ALL" covering every NodeSet
	// of the cluster. Topologies may overlap: Slurm lets a node belong to several topologies at
	// once, so the same NodeSet can be described as a tree in one and as blocks in another.
	//
	// +kubebuilder:validation:Optional
	NodeSetRefs []string `json:"nodeSetRefs,omitempty"`
}

// TopologyPlugin is a discriminated union: Type picks the plugin, and the remaining fields
// apply only to the matching plugin.
type TopologyPlugin struct {
	// Type identifies the topology plugin backing this topology.
	//
	// "flat" applies no placement optimization and lists no nodes. It is what a cluster with no
	// fabric to optimize on should use, and the only way to describe such nodes without inventing a
	// switch hierarchy for them. A partition still has to reach it, through TopologyRef or by the
	// topology being the ClusterDefault.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=tree;block;flat
	Type string `json:"type"`

	// BlockSizes is the planning base block size followed by any higher-level block sizes to
	// enforce. Each successive value must be a power of two larger than the previous one.
	// Applies only to Type "block"; it maps to the block_sizes attribute of topology.yaml.
	//
	// +kubebuilder:validation:Optional
	BlockSizes []int `json:"blockSizes,omitempty"`
}

type MPIConfig struct {
	// Semicolon separated list of environment variables to be set in job environments to be used by PMIx.
	// Defaults to "OMPI_MCA_btl_tcp_if_include=eth0" to avoid "lo" and "docker" interfaces to be selected by OpenMPI.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="OMPI_MCA_btl_tcp_if_include=eth0"
	PMIxEnv string `json:"pmixEnv,omitempty"`
}

// PlugStackConfig represents the Plugin stack configurations in `plugstack.conf`.
type PlugStackConfig struct {
	// Pyxis represents the 'Pyxis' SPANK plugin configuration.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={ required: true, useSquashfuse: false, importerPath: "/opt/slurm_scripts/pyxis_caching_importer.sh" }
	Pyxis PluginConfigPyxis `json:"pyxis,omitempty"`

	// NcclDebug represents the 'NCCL Debug' SPANK plugin configuration.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={ required: false, enabled: false, logLevel: "INFO", outputToFile: true, outputToStdOut: false, outputDirectory: "/opt/soperator-outputs/local/nccl_logs" }
	NcclDebug PluginConfigNcclDebug `json:"ncclDebug,omitempty"`

	// NcclInspectorPreConf represents the NCCL Inspector Pre-Configuration SPANK plugin configuration.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={ required: false, enabled: true, dumpDir: "/opt/soperator-outputs/shared/nccl_profiles/%j/%s", dumpVerbose: false, dumpThreadIntervalMicroseconds: 1000000 }
	NcclInspectorPreConf PluginConfigNcclInspectorPreConf `json:"ncclInspectorPreConf,omitempty"`

	// PluginConfigCustom represents a configuration of custom SPANK plugins.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={}
	CustomPlugins []PluginConfigCustom `json:"customPlugins,omitempty"`
}

// PluginConfigPyxis represents the Pyxis SPANK plugin configuration.
type PluginConfigPyxis struct {
	// Required defines if Pyxis is 'required' for SLURM.
	// Otherwise, 'optional'.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	Required *bool `json:"required,omitempty"`

	// UseSquashfuse enables Pyxis to start importer-produced SquashFS images directly through squashfuse.
	// When disabled, Pyxis still uses ImporterPath for image caching but lets Enroot create the runtime rootfs.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	UseSquashfuse *bool `json:"useSquashfuse,omitempty"`

	// Path to the executable for pyxis importer extension.
	// File should be available to execute for every user in Slurm.
	// More docs: https://github.com/NVIDIA/pyxis/tree/v0.23.0/importers.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="/opt/slurm_scripts/pyxis_caching_importer.sh"
	ImporterPath string `json:"importerPath,omitempty"`

	// ContainerImageSave represents an absolute path to the file or directory where SquashFS files will be stored.
	// If the specified file or directory already exists, it will be reused.
	// If the path does not exist, it will be created.
	//
	// A directory path must end with '/' (e.g., /path/to/directory/ vs. /path/to/file).
	// If the image name contains '/', a nested directory will be created under the specified path (if it is a directory).
	// If the option argument is empty (""), SquashFS files will not be stored.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:deprecation:warning="The ContainerImageSave field is deprecated and will be removed in a future release"
	ContainerImageSave string `json:"containerImageSave,omitempty"`
}

// PluginConfigNcclDebug represents the NCCL Debug SPANK plugin configuration.
type PluginConfigNcclDebug struct {
	// Required defines if NCCL Debug is 'required' for SLURM.
	// Otherwise, 'optional'.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Required bool `json:"required,omitempty"`

	// Enabled defines whether to enable the plugin.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled *bool `json:"enabled,omitempty"`

	// LogLevel defines NCCL's log level to be forced.
	//
	// +kubebuilder:validation:Enum=VERSION;WARN;INFO;TRACE
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="INFO"
	LogLevel string `json:"logLevel,omitempty"`

	// OutputToFile defines whether to additionally redirect `NCCL_DEBUG` outputs to the output file.
	// Output filename will have the following format:
	//  <WORKER_NAME>.<JOB_ID>.<STEP_ID>.out
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	OutputToFile bool `json:"outputToFile,omitempty"`

	// OutputToStdOut defines whether to additionally redirect `NCCL_DEBUG` outputs to the standard output stream.
	// This will make `NCCL_DEBUG` logs being present in job output.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	OutputToStdOut bool `json:"outputToStdOut,omitempty"`

	// OutputDirectory defines a directory path where OutputToFile has to be created.
	//
	// The path could be both absolute or relative (to where `srun` or `sbatch` are being called from).
	// The trailing slash is possible.
	//
	// If the path does not exist, it will be created by the plugin.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="/opt/soperator-outputs/local/nccl_logs"
	OutputDirectory string `json:"outputDirectory,omitempty"`
}

// PluginConfigNcclInspectorPreConf represents the NCCL Inspector Pre-Configuration SPANK plugin configuration.
//
// See: https://github.com/nebius/slurm-plugins/tree/main/spank/nccl-inspector-preconf
type PluginConfigNcclInspectorPreConf struct {
	// Required defines if NCCL Inspector Pre-Configuration is 'required' for SLURM.
	// Otherwise, 'optional'.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Required *bool `json:"required,omitempty"`

	// Enabled defines whether to enable the plugin.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	Enabled *bool `json:"enabled,omitempty"`

	// ProfilerPlugin defines a file path to NCCL Inspector's SO file.
	//
	// If empty, the plugin picks the path for the worker's architecture
	// (/usr/lib/<arch>-linux-gnu/libnccl-profiler-inspector.so).
	//
	// +kubebuilder:validation:Optional
	ProfilerPlugin string `json:"profilerPlugin,omitempty"`

	// DumpDir defines a directory path where NCCL profiles will be dumped into.
	//
	// If the path does not exist, it will be created by the plugin.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="/opt/soperator-outputs/shared/nccl_profiles/%j/%s"
	DumpDir string `json:"dumpDir,omitempty"`

	// DumpVerbose defines if the NCCL profile dumps should be verbose.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	DumpVerbose *bool `json:"dumpVerbose,omitempty"`

	// DumpThreadIntervalMicroseconds defines an interval between NCCL Inspector dump thread runs in microseconds.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=1000000
	DumpThreadIntervalMicroseconds uint64 `json:"dumpThreadIntervalMicroseconds,omitempty"`
}

// PluginConfigCustom represents a custom SPANK plugin configuration.
type PluginConfigCustom struct {
	// Required defines if the plugin is 'required' for SLURM.
	// Otherwise, 'optional'.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Required bool `json:"required,omitempty"`

	// Path defines an absolute path to the plugin's shared library file.
	// It could be just a filename of the library if it's located inside `/usr/lib/<ARCH>-linux-gnu/slurm/`.
	//
	// +kubebuilder:validation:Required
	Path string `json:"path"`

	// Arguments define a map of key-value arguments provided to the plugin.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={}
	Arguments map[string]string `json:"arguments,omitempty"`
}

// SConfigController represents the SConfig Controller configuration
// +kubebuilder:validation:XValidation:rule="!has(self.reconfigureWaitTimeout) || !has(self.reconfigurePollInterval) || duration(self.reconfigureWaitTimeout) > duration(self.reconfigurePollInterval)",message="ReconfigureWaitTimeout must be greater than ReconfigurePollInterval"
type SConfigController struct {
	Node      SlurmNode     `json:"node,omitempty"`
	Container NodeContainer `json:"container,omitempty"`

	// RunAsUid defines UID to run SConfigController process
	// This will be manifested as UID of files maintained by SConfigController
	// Defaults to whatever is set in sconfigcontroller image
	// +kubebuilder:validation:Optional
	RunAsUid *int64 `json:"runAsUid,omitempty"`

	// RunAsGid defines GID to run SConfigController process
	// This will be manifested as GID of files maintained by SConfigController
	// Defaults to whatever is set in sconfigcontroller image
	// +kubebuilder:validation:Optional
	RunAsGid *int64 `json:"runAsGid,omitempty"`

	// ReconfigurePollInterval defines the interval for polling node restart status during reconfiguration.
	// Defaults to 20s
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="20s"
	ReconfigurePollInterval *string `json:"reconfigurePollInterval,omitempty"`

	// ReconfigureWaitTimeout defines the maximum time to wait for all nodes to restart during reconfiguration.
	// Must be greater than ReconfigurePollInterval. Defaults to 1m
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="5m"
	ReconfigureWaitTimeout *string `json:"reconfigureWaitTimeout,omitempty"`

	// HostUsers controls if the pod containers can use the host user namespace
	//
	// +kubebuilder:validation:Optional
	HostUsers *bool `json:"hostUsers,omitempty"`

	// ServiceAccountName is the name of the ServiceAccount to use for sconfigcontroller pods.
	// This field is required and must reference an existing ServiceAccount.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ServiceAccountName string `json:"serviceAccountName"`
}

// +kubebuilder:validation:XValidation:rule="self.configType != 'structured' || size(self.partitions) > 0",message="Structured partition configuration requires at least one partition"
type PartitionConfiguration struct {
	// ConfigType defines what behaviour should be used for partition generation.
	//
	// PartitionConfigTypeDefault - generates 3 standard partitions:
	//  - `main` - Default partition for regular jobs (PriorityTier=10)
	//  - `hidden` - Hidden partition for administrative tasks (Hidden=YES)
	//
	// PartitionConfigTypeCustom - uses raw partition configuration strings from RawConfig.
	//
	// PartitionConfigTypeStructured - enables NodeSet references and structured partition definitions.
	//
	// +kubebuilder:validation:Enum=default;custom;structured
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="default"
	ConfigType string `json:"configType,omitempty"`

	// RawConfig defines partition configuration as list of string started with PartitionName.
	// It is used when ConfigType == PartitionConfigTypeCustom.
	//
	// Example for custom ConfigType:
	//  - PartitionName=low_priority  Nodes=worker-[0-15]  Default=YES MaxTime=INFINITE State=UP PriorityTier=1
	//  - PartitionName=high_priority Nodes=worker-[10-20] Default=NO  MaxTime=INFINITE State=UP PriorityTier=2
	//
	// +kubebuilder:validation:Optional
	RawConfig []string `json:"rawConfig,omitempty"`

	// Partitions define partition configuration as a list of structured Partition[s].
	// It is used when ConfigType == PartitionConfigTypeStructured.
	//
	// +kubebuilder:validation:Optional
	Partitions []Partition `json:"partitions,omitempty"`
}

const (
	// PartitionConfigTypeDefault behaves to generate `main` and `hidden` partitions automatically.
	PartitionConfigTypeDefault = "default"
	// PartitionConfigTypeCustom behaves to use custom raw config.
	PartitionConfigTypeCustom = "custom"
	// PartitionConfigTypeStructured behaves to use custom structured partition configuration.
	PartitionConfigTypeStructured = "structured"
)

// Partition defines a structured configuration of Partition configuration.
type Partition struct {
	// Name defines a name of the Partition.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// IsAll allows to define a Partition including all nodes in the cluster.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	IsAll bool `json:"isAll,omitempty"`

	// NodeSetRefs allows to define a Partition including specific NodeSet[s].
	// Each value must be unique and correspond to one of the NodeSet.Metadata.Name,
	// or to one of the NodeSet.Spec.AggregateSlurmNodeSets covering every NodeSet listing it.
	//
	// +kubebuilder:validation:Optional
	NodeSetRefs []string `json:"nodeSetRefs,omitempty"`

	// TopologyRef binds the Partition to one of Topology.Topologies by name, rendering
	// Topology=<name> on the partition line. When empty, the partition uses the topology marked
	// ClusterDefault. A reference that resolves to no defined topology is dropped.
	//
	// +kubebuilder:validation:Optional
	TopologyRef string `json:"topologyRef,omitempty"`

	// Config allows to provide additional configuration for a Partition regarding https://slurm.schedmd.com/slurm.conf.html#SECTION_PARTITION-CONFIGURATION.
	//
	// Example:
	//  Default=NO MaxTime=8:00:00 AllowGroups=ml-team State=UP
	//
	// +kubebuilder:validation:Optional
	Config string `json:"config,omitempty"`
}

type HealthCheckConfig struct {
	// HealthCheckInterval defines interval for health check run in seconds.
	//
	// +kubebuilder:validation:Required
	HealthCheckInterval int32 `json:"healthCheckInterval"`

	// HealthCheckProgram defines program for health check run.
	//
	// +kubebuilder:validation:Required
	HealthCheckProgram string `json:"healthCheckProgram"`

	// HealthCheckNodeState identifies what node states should execute the HealthCheckProgram.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinItems=1
	HealthCheckNodeState []HealthCheckNodeState `json:"healthCheckNodeState"`
}

type HealthCheckNodeState struct {
	// State identifies node state on which HealthCheckProgram should be executed.
	//
	// +kubebuilder:validation:Enum=ALLOC;ANY;CYCLE;IDLE;NONDRAINED_IDLE;MIXED
	// +kubebuilder:validation:Required
	State string `json:"state"`
}

type PopulateJail struct {
	// Image defines the populate jail container image
	//
	// +kubebuilder:validation:Required
	Image string `json:"image"`

	// ImagePullPolicy defines the image pull policy
	//
	// +kubebuilder:validation:Enum=Always;Never;IfNotPresent
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="IfNotPresent"
	ImagePullPolicy corev1.PullPolicy `json:"imagePullPolicy,omitempty"`

	// ImagePullSecrets is a list of secret names in the same namespace used for pulling the container's image.
	//
	// +kubebuilder:validation:Optional
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// K8sNodeFilterName defines the Kubernetes node filter name associated with the Slurm node.
	// Must correspond to the name of one of [K8sNodeFilter]
	//
	// +kubebuilder:validation:Required
	K8sNodeFilterName string `json:"k8sNodeFilterName"`

	// JailSnapshotVolume represents configuration of the volume containing the initial content of the jail root
	// directory. If not set, the default content is used (the Image already includes this default content)
	//
	// +kubebuilder:validation:Optional
	JailSnapshotVolume *NodeVolume `json:"jailSnapshotVolume,omitempty"`

	// Overwrite defines whether to overwrite content on the jail volume if it's already populated.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Overwrite bool `json:"overwrite"`

	// AppArmorProfile defines the AppArmor profile for the Slurm node
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="unconfined"
	AppArmorProfile string `json:"appArmorProfile,omitempty"`

	// PriorityClass for PopulateJail job
	//
	// +kubebuilder:validation:Optional
	PriorityClass string `json:"priorityClass,omitempty"`

	// HostUsers controls if the pod containers can use the host user namespace
	//
	// +kubebuilder:validation:Optional
	HostUsers *bool `json:"hostUsers,omitempty"`
}

// K8sNodeFilter defines the k8s node filter used in Slurm node specifications
type K8sNodeFilter struct {
	// Name defines the name of the filter
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Affinity defines the desired affinity for the node
	// NOTE: Affinity could not be set if NodeSelector is specified
	//
	// +kubebuilder:validation:Optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// Tolerations define the desired tolerations for the node
	//
	// +kubebuilder:validation:Optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// NodeSelector defines the desired selector for the node
	//
	// NOTE: NodeSelector could not be set if Affinity is specified
	//
	// +kubebuilder:validation:Optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
}

// VolumeSource defines the source for the volume
type VolumeSource struct {
	corev1.VolumeSource `json:",inline"`

	// Name defines the name of the volume source
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// Secrets define the [corev1.Secret] references needed for Slurm cluster operation
type Secrets struct {
	// SshdKeysName defines name of the [corev1.Secret] with ssh keys for SSHD server
	// +kubebuilder:validation:Optional
	SshdKeysName string `json:"sshdKeysName,omitempty"`
}

// SlurmNodes define the desired state of the Slurm nodes
type SlurmNodes struct {
	// Accounting represents the Slurm accounting node and database configuration
	//
	// TODO: Making accounting optional requires SlurmNode.K8sNodeFilterName to be optional.
	// +kubebuilder:validation:Required
	Accounting SlurmNodeAccounting `json:"accounting"`

	// Controller represents the Slurm controller node configuration
	//
	// +kubebuilder:validation:Required
	Controller SlurmNodeController `json:"controller"`

	// Login represents the Slurm login node configuration
	//
	// +kubebuilder:validation:Required
	Login SlurmNodeLogin `json:"login"`

	// Exporter represents the Slurm exporter node configuration
	//
	// TODO: Making exporter optional requires SlurmNode.K8sNodeFilterName to be optional.
	// +kubebuilder:validation:Required
	Exporter SlurmExporter `json:"exporter"`

	// Rest represents the Slurm REST API node configuration
	//
	// +kubebuilder:validation:Required
	Rest SlurmRest `json:"rest"`
}

// SlurmRest represents the Slur REST API configuration
type SlurmRest struct {
	SlurmNode `json:",inline"`

	// Enabled defines whether the SlurmRest is enabled
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled bool `json:"enabled,omitempty"`

	// ThreadCount defines the number of threads for slurmrestd
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=2
	// +kubebuilder:validation:Maximum=1024
	// +kubebuilder:default=3
	ThreadCount *int32 `json:"threadCount,omitempty"`

	// MaxConnections defines the maximum number of connections for slurmrestd
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=2
	// +kubebuilder:default=10
	MaxConnections *int32 `json:"maxConnections,omitempty"`

	// SlurmRestNode represents the Slurm REST API daemon configuration
	//
	// +kubebuilder:validation:Optional
	SlurmRestNode NodeContainer `json:"rest,omitempty"`
}

// SlurmNodeAccounting represents the Slurm accounting configuration
type SlurmNodeAccounting struct {
	SlurmNode `json:",inline"`

	// Enabled defines whether the SlurmDBD is enabled
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled bool `json:"enabled,omitempty"`

	// Slurmdbd represents the Slurm database daemon configuration
	//
	// +kubebuilder:validation:Optional
	Slurmdbd NodeContainer `json:"slurmdbd,omitempty"`

	// Munge represents the Slurm munge configuration
	//
	// +kubebuilder:validation:Optional
	Munge NodeContainer `json:"munge,omitempty"`

	// ExternalDB represents the external database configuration of connection string
	//
	// +kubebuilder:validation:Optional
	ExternalDB ExternalDB `json:"externalDB,omitempty"`
	// MariaDbOpeator represents the MariaDB CRD configuration
	//
	// +kubebuilder:validation:Optional
	MariaDbOperator MariaDbOperator `json:"mariadbOperator,omitempty"`
	// SlurmdbdConfig represents some the SlurmDBD.conf configuration
	//
	// +kubebuilder:validation:Optional
	SlurmdbdConfig SlurmdbdConfig `json:"slurmdbdConfig,omitempty"`

	// SlurmConfig represents the Slurm accounting configuration in slurm.conf
	//
	// +kubebuilder:validation:Optional
	SlurmConfig AccountingSlurmConf `json:"slurmConfig,omitempty"`
}

// ExternalDB represents the external database configuration of connection string
type ExternalDB struct {
	// Enabled defines whether the external database is enabled
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`
	// Host for connection string to the SlurmDBD database
	//
	// +kubebuilder:validation:Optional
	Host string `json:"host"`
	// Port for connection string to the SlurmDBD database
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=3306
	Port int32 `json:"port"`
	// Key defines the key of username and password in the secret
	//
	// +kubebuilder:validation:Optional
	User string `json:"user"`
	// PasswordSecretKeyRef defines the reference to the secret with the password key for the external database.
	// Either this or tls.clientCertSecretName must be provided as client credentials.
	//
	// +kubebuilder:validation:Optional
	PasswordSecretKeyRef PasswordSecretKeyRef `json:"passwordSecretKeyRef"`
	// TLS provides the configuration required to establish TLS connection with the external MariaDB.
	//
	// +kubebuilder:validation:Optional
	TLS ExternalDBTLSConfig `json:"tls,omitempty"`
	// StorageParameters defines the list of additional parameters to set in slurmdbd.conf's StorageParameters.
	// Some values here may be overridden by TLS configuration
	//
	// +kubebuilder:validation:Optional
	StorageParameters map[string]string `json:"storageParameters,omitempty"`
}

type ExternalDBTLSConfig struct {
	// ServerCASecretRef defines the reference to a Secret containing the MariaDB server CA certificates.
	// The secret should contain a 'ca.crt' key.
	// If set, it overrides SSL_CA value in storageParameters
	//
	// +kubebuilder:validation:Optional
	ServerCASecretRef string `json:"serverCASecretRef,omitempty"`
	// ClientCertSecretName defines the reference to a Kubernetes TLS Secret (with tls.crt and tls.key files).
	// Either this or passwordSecretKeyRef must be provided as client credentials.
	// If set, it overrides SSL_CERT and SSL_KEY values in storageParameters
	//
	// +kubebuilder:validation:Optional
	ClientCertSecretRef string `json:"clientCertSecretRef,omitempty"`
}

type PasswordSecretKeyRef struct {
	// Name defines the name of the secret
	//
	// +kubebuilder:validation:Optional
	Name string `json:"name"`
	// Key defines the key of password in the secret (do not put here the password, just name of the key in the secret)
	//
	// +kubebuilder:validation:Optional
	Key string `json:"key"`
}

type MariaDbOperator struct {
	// +kubebuilder:validation:Optional
	Enabled bool `json:"enabled"`

	// If enabled, secret cannot be deleted until custom resource slurmcluster is deleted
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	// +kubebuilder:validation:Immutable
	ProtectedSecret bool `json:"protectedSecret"`

	NodeContainer      `json:",inline"`
	PodSecurityContext *mariadbv1alpha1.PodSecurityContext `json:"podSecurityContext,omitempty"`
	SecurityContext    *mariadbv1alpha1.SecurityContext    `json:"securityContext,omitempty"`
	Replicas           int32                               `json:"replicas,omitempty"`
	Metrics            MariadbMetrics                      `json:"metrics,omitempty"`
	Replication        *mariadbv1alpha1.Replication        `json:"replication,omitempty"`
	Storage            mariadbv1alpha1.Storage             `json:"storage,omitempty"`
	// PriorityClassName to be used in the MariaDB Pod.
	//
	// +kubebuilder:validation:Optional
	PriorityClassName string `json:"priorityClassName,omitempty"`
}

type MariadbMetrics struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	Enabled bool `json:"enabled,omitempty"`
}

type SlurmdbdConfig struct {
	// +kubebuilder:validation:Enum="yes";"no"
	// +kubebuilder:default="yes"
	ArchiveEvents string `json:"archiveEvents,omitempty"`
	// +kubebuilder:validation:Enum="yes";"no"
	// +kubebuilder:default="yes"
	ArchiveJobs string `json:"archiveJobs,omitempty"`
	// +kubebuilder:validation:Enum="yes";"no"
	// +kubebuilder:default="yes"
	ArchiveResvs string `json:"archiveResvs,omitempty"`
	// +kubebuilder:validation:Enum="yes";"no"
	// +kubebuilder:default="no"
	ArchiveSteps string `json:"archiveSteps,omitempty"`
	// +kubebuilder:validation:Enum="yes";"no"
	// +kubebuilder:default="no"
	ArchiveSuspend string `json:"archiveSuspend,omitempty"`
	// +kubebuilder:validation:Enum="yes";"no"
	// +kubebuilder:default="no"
	ArchiveTXN string `json:"archiveTXN,omitempty"`
	// +kubebuilder:validation:Enum="yes";"no"
	// +kubebuilder:default="yes"
	ArchiveUsage string `json:"archiveUsage,omitempty"`
	// +kubebuilder:validation:Enum="quiet";"fatal";"error";"info";"verbose";"debug";"debug2";"debug3";"debug4";"debug5"
	// +kubebuilder:default="info"
	DebugLevel string `json:"debugLevel,omitempty"`
	// +kubebuilder:default=2
	TCPTimeout int16 `json:"tcpTimeout,omitempty"`
	// +kubebuilder:default="1month"
	PurgeEventAfter string `json:"purgeEventAfter,omitempty"`
	// +kubebuilder:default="12month"
	PurgeJobAfter string `json:"purgeJobAfter,omitempty"`
	// +kubebuilder:default="1month"
	PurgeResvAfter string `json:"purgeResvAfter,omitempty"`
	// +kubebuilder:default="1month"
	PurgeStepAfter string `json:"purgeStepAfter,omitempty"`
	// +kubebuilder:default="1month"
	PurgeSuspendAfter string `json:"purgeSuspendAfter,omitempty"`
	// +kubebuilder:default="12month"
	PurgeTXNAfter string `json:"purgeTXNAfter,omitempty"`
	// +kubebuilder:default="24month"
	PurgeUsageAfter string `json:"purgeUsageAfter,omitempty"`
	// +kubebuilder:validation:Optional
	PrivateData string `json:"privateData,omitempty"`
	// +kubebuilder:validation:Enum="AuditRPCs";"DB_ARCHIVE";"DB_ASSOC";"DB_EVENT";"DB_JOB";"DB_QOS";"DB_QUERY";"DB_RESERVATION";"DB_RESOURCE";"DB_STEP";"DB_TRES";"DB_USAGE";"Network"
	// +kubebuilder:validation
	DebugFlags string `json:"debugFlags,omitempty"`
}

type AccountingSlurmConf struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern="^((Billing|CPU|Mem|VMem|Node|Energy|Pages|FS/Disk|FS/Lustre|Gres/gpu)(,)?)+$"
	// +kubebuilder:default="CPU,Mem,Node,VMem,Gres/gpu"
	AccountingStorageTRES *string `json:"accountingStorageTRES,omitempty"`
	// +kubebuilder:validation:Optional
	AccountingStoreFlags *string `json:"accountingStoreFlags,omitempty"`
	// +kubebuilder:validation:Optional
	AcctGatherInterconnectType *string `json:"acctGatherInterconnectType,omitempty"`
	// +kubebuilder:validation:Optional
	AcctGatherFilesystemType *string `json:"acctGatherFilesystemType,omitempty"`
	// +kubebuilder:validation:Optional
	AcctGatherProfileType *string `json:"acctGatherProfileType,omitempty"`
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum="jobacct_gather/linux";"jobacct_gather/cgroup";"jobacct_gather/none"
	// +kubebuilder:default="jobacct_gather/none"
	JobAcctGatherType *string `json:"jobAcctGatherType,omitempty"`
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=0
	JobAcctGatherFrequency *int `json:"jobAcctGatherFrequency,omitempty"`
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum="NoShared";"UsePss";"OverMemoryKill";"DisableGPUAcct"
	JobAcctGatherParams *string `json:"jobAcctGatherParams,omitempty"`
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=0
	PriorityWeightAge *int16 `json:"priorityWeightAge,omitempty"`
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=0
	PriorityWeightFairshare *int16 `json:"priorityWeightFairshare,omitempty"`
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=0
	PriorityWeightQOS *int16 `json:"priorityWeightQOS,omitempty"`
	// +kubebuilder:validation:Optional
	PriorityWeightTRES *string `json:"priorityWeightTRES,omitempty"`
}

// SlurmNodeController defines the configuration for the Slurm controller node
type SlurmNodeController struct {
	// CustomInitContainers represent additional init containers that should be added to created Pods
	//
	// +kubebuilder:validation:Optional
	CustomInitContainers []corev1.Container `json:"customInitContainers,omitempty"`

	// K8sNodeFilterName defines the Kubernetes node filter name associated with the Slurm node.
	// Must correspond to the name of one of [K8sNodeFilter]
	//
	// +kubebuilder:validation:Required
	K8sNodeFilterName string `json:"k8sNodeFilterName"`

	// HostUsers controls if the pod containers can use the host user namespace
	//
	// +kubebuilder:validation:Optional
	HostUsers *bool `json:"hostUsers,omitempty"`

	// TerminationGracePeriodSeconds is the time allowed for the controller pod to shut down,
	// including saving slurmctld state, before Kubernetes forcibly terminates it.
	// Zero requests immediate termination.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=120
	TerminationGracePeriodSeconds *int64 `json:"terminationGracePeriodSeconds,omitempty"`

	// Slurmctld represents the Slurm control daemon configuration
	//
	// +kubebuilder:validation:Required
	Slurmctld NodeContainer `json:"slurmctld"`

	// Munge represents the Slurm munge configuration
	//
	// +kubebuilder:validation:Required
	Munge NodeContainer `json:"munge"`

	SidecarSSSD `json:",inline"`

	// Volumes represents the volume configurations for the controller node
	//
	// +kubebuilder:validation:Required
	Volumes SlurmNodeControllerVolumes `json:"volumes"`

	// PriorityClass for Slurm controller pods
	//
	// +kubebuilder:validation:Optional
	PriorityClass string `json:"priorityClass,omitempty"`

	// ServiceAccountName is the name of the ServiceAccount to use for power-manager.
	// The power-manager binary runs inside slurmctld pod and is called by Slurm's ResumeProgram/SuspendProgram
	// to manage ephemeral node power states by updating NodeSetPowerState CRs.
	// If empty, power management for ephemeral nodes will not be available.
	//
	// +kubebuilder:validation:Optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// OpenMetrics configures slurmctld's native OpenMetrics endpoint
	// (https://slurm.schedmd.com/metrics.html) and the Prometheus ServiceMonitor
	// that scrapes it. When enabled, sets MetricsType=metrics/openmetrics in
	// slurm.conf and renders a ServiceMonitor against the slurmctld Service.
	// The endpoint is unauthenticated HTTP on the slurmctld port.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={enabled: true, serviceMonitor: {interval: "30s", scrapeTimeout: "28s"}}
	OpenMetrics OpenMetrics `json:"openMetrics,omitempty"`
}

// SlurmNodeControllerVolumes define the volumes for the Slurm controller node
type SlurmNodeControllerVolumes struct {
	// Spool represents the spool data volume configuration
	//
	// +kubebuilder:validation:Required
	Spool NodeVolume `json:"spool"`

	// Jail represents the jail data volume configuration
	//
	// +kubebuilder:validation:Required
	Jail NodeVolume `json:"jail"`

	// CustomMounts represents the custom mount configurations
	//
	// +kubebuilder:validation:Optional
	CustomMounts []NodeVolumeMount `json:"customMounts,omitempty"`
}

// SlurmNodeLogin defines the configuration for the Slurm login node
// +kubebuilder:validation:XValidation:rule="!has(self.autoscaling) || !self.autoscaling.enabled || (has(self.sshd.resources) && 'cpu' in self.sshd.resources && quantity(string(self.sshd.resources['cpu'])).compareTo(quantity('0')) > 0)",message="sshd.resources.cpu must be greater than zero when autoscaling is enabled"
type SlurmNodeLogin struct {
	SlurmNode `json:",inline"`

	// Sshd represents the SSH daemon service configuration
	//
	// +kubebuilder:validation:Required
	Sshd NodeContainer `json:"sshd"`

	// Munge represents the Slurm munge configuration
	//
	// +kubebuilder:validation:Required
	Munge NodeContainer `json:"munge"`

	SidecarSSSD `json:",inline"`

	// SshdServiceType represents the service type for the SSH daemon
	// Must be one of [corev1.ServiceTypeLoadBalancer] or [corev1.ServiceTypeNodePort]
	//
	// +kubebuilder:validation:Required
	SshdServiceType corev1.ServiceType `json:"sshdServiceType"`

	// SshdServiceAnnotations represent K8S annotations that should be added to the Login node service
	//
	// +kubebuilder:validation:Optional
	SshdServiceAnnotations map[string]string `json:"sshdServiceAnnotations,omitempty"`

	// SSHDConfigMapRefName is the name of the SSHD config, which runs in login container
	//
	// +kubebuilder:validation:Optional
	SSHDConfigMapRefName string `json:"sshdConfigMapRefName,omitempty"`

	// SshRootPublicKeys represents the list of public authorized_keys for SSH connection to Slurm login nodes
	//
	// +kubebuilder:validation:Required
	SshRootPublicKeys []string `json:"sshRootPublicKeys"`

	// SshdServiceLoadBalancerIP represents the static IP address of the LoadBalancer service
	//
	// +kubebuilder:validation:Optional
	SshdServiceLoadBalancerIP string `json:"sshdServiceLoadBalancerIP,omitempty"`

	// SshdServiceLoadBalancerSourceRanges represents the source IP ranges for LoadBalancer service
	//
	// +kubebuilder:validation:Optional
	SshdServiceLoadBalancerSourceRanges []string `json:"sshdServiceLoadBalancerSourceRanges,omitempty"`

	// SshdServiceNodePort represents the port to be opened on nodes in case of NodePort type of service
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=0
	SshdServiceNodePort int32 `json:"sshdServiceNodePort,omitempty"`

	// Volumes represents the volume configurations for the login node
	//
	// +kubebuilder:validation:Required
	Volumes SlurmNodeLoginVolumes `json:"volumes"`

	// UserIsolation defines per-user cgroup resource isolation for SSH sessions on login nodes
	//
	// +kubebuilder:validation:Optional
	UserIsolation *LoginUserIsolation `json:"userIsolation,omitempty"`

	// UpdateStrategy selects delayed operator-managed replacement (delayedRollout) or immediate
	// StatefulSet rolling replacement (rollingUpdate). Omitted values default to delayedRollout.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=delayedRollout;rollingUpdate
	// +kubebuilder:default="delayedRollout"
	UpdateStrategy consts.UpdateStrategy `json:"updateStrategy,omitempty"`

	// UpdatePolicy controls delayed replacement of outdated login pods when UpdateStrategy is delayedRollout.
	// Omitted settings use the default notice without a maintenance schedule.
	// Policy edits recalculate existing deadlines from each pod's original announcement time.
	// A recalculated deadline may move earlier or later; the announcement time is preserved.
	//
	// +kubebuilder:validation:Optional
	UpdatePolicy *LoginUpdatePolicy `json:"updatePolicy,omitempty"`

	// Autoscaling defines CPU-based horizontal scaling for login pods
	//
	// +kubebuilder:validation:Optional
	Autoscaling *LoginAutoscaling `json:"autoscaling,omitempty"`

	// Docker defines Docker support for SSH sessions on login nodes.
	// A writable jail sub-mount at /mnt/image-storage and login user isolation are required when enabled.
	//
	// +kubebuilder:validation:Optional
	Docker *LoginDocker `json:"docker,omitempty"`
}

// LoginUpdatePolicy defines when outdated login pods are replaced with the delayedRollout strategy.
// Authorized early restart requests bypass the notice period and maintenance schedule.
type LoginUpdatePolicy struct {
	// MinNotice is the minimum delay before an automatic replacement, expressed as a Go duration.
	// An explicit zero disables the delay; omitted values default to 720h (30 days).
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="720h"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('0s')",message="minNotice must not be negative"
	MinNotice *metav1.Duration `json:"minNotice,omitempty"`

	// Schedule optionally aligns replacement with the first maintenance time at or after the notice period.
	// When omitted, the deadline is exactly MinNotice after announcement.
	// A configured value must be a nonempty standard five-field cron expression.
	// Cron defaults to UTC and accepts a CRON_TZ or TZ timezone prefix.
	// Aliases and interval descriptors are not supported.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	Schedule *string `json:"schedule,omitempty"`
}

// LoginAutoscaling defines CPU-based horizontal scaling for login pods.
// When enabled, its replica bounds override the configured login replica count.
// +kubebuilder:validation:XValidation:rule="!self.enabled || self.maxReplicas >= self.minReplicas",message="maxReplicas must be at least minReplicas when autoscaling is enabled"
type LoginAutoscaling struct {
	// Enabled turns on horizontal scaling for login pods
	//
	// +kubebuilder:validation:Required
	Enabled bool `json:"enabled"`

	// MinReplicas is the minimum number of login pods
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	MinReplicas int32 `json:"minReplicas"`

	// MaxReplicas is the maximum number of login pods
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	MaxReplicas int32 `json:"maxReplicas"`

	// TargetCPUUtilizationPercentage is the target average SSHD CPU utilization
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=70
	TargetCPUUtilizationPercentage int32 `json:"targetCPUUtilizationPercentage,omitempty"`
}

// LoginDocker defines Docker support for SSH sessions on login nodes.
type LoginDocker struct {
	// Enabled starts a rootful Docker daemon and routes container workloads into per-user cgroups.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled *bool `json:"enabled,omitempty"`
}

// LoginUserIsolation defines per-user cgroup v2 limits applied to each SSH session on login nodes.
// Each user's session processes are placed into a dedicated child cgroup of the sshd container,
// so one user cannot exhaust the memory or monopolize the CPU of the whole login node.
// Requires cgroup v2 on the Kubernetes node.
// +kubebuilder:validation:XValidation:rule="!has(self.memoryHigh) || !has(self.memoryMax) || quantity(self.memoryHigh).compareTo(quantity(self.memoryMax)) <= 0",message="memoryHigh must not exceed memoryMax"
// +kubebuilder:validation:XValidation:rule="has(self.memoryHigh) == has(self.memoryMax)",message="memoryHigh and memoryMax must be specified together or both omitted"
type LoginUserIsolation struct {
	// Enabled turns on placement of each SSH session into a per-user cgroup
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled *bool `json:"enabled,omitempty"`

	// MemoryHigh is the per-user memory throttling threshold (cgroup v2 memory.high).
	// The kernel throttles and reclaims a user's memory above this value before OOM.
	// Must be lower than the sshd container memory limit.
	// Must be specified together with memoryMax.
	// When unset, it is derived as 40% of the sshd container memory limit
	//
	// +kubebuilder:validation:Optional
	MemoryHigh *resource.Quantity `json:"memoryHigh,omitempty"`

	// MemoryMax is the per-user hard memory limit (cgroup v2 memory.max).
	// The OOM killer is scoped to the user's own cgroup when this limit is hit.
	// Must be lower than the sshd container memory limit.
	// Must be specified together with memoryHigh.
	// When unset, it is derived as 50% of the sshd container memory limit
	//
	// +kubebuilder:validation:Optional
	MemoryMax *resource.Quantity `json:"memoryMax,omitempty"`

	// CPUWeight is the per-user CPU weight (cgroup v2 cpu.weight).
	// CPU is shared proportionally between users under contention; idle CPU stays fully usable
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10000
	// +kubebuilder:default=100
	CPUWeight int64 `json:"cpuWeight,omitempty"`

	// CPUQuota is the hard per-user CPU limit in CPUs (cgroup v2 cpu.max quota), e.g. "8" or "500m".
	// A user cannot use more CPU time than this even when the node is idle.
	// When unset, the CPU usage of a user is not capped
	//
	// +kubebuilder:validation:Optional
	CPUQuota *resource.Quantity `json:"cpuQuota,omitempty"`

	// CPUPeriod is the enforcement period of cpuQuota in microseconds (cgroup v2 cpu.max period).
	// Shorter periods make throttling smoother, longer periods tolerate bursts better
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1000
	// +kubebuilder:validation:Maximum=1000000
	// +kubebuilder:default=100000
	CPUPeriod int64 `json:"cpuPeriod,omitempty"`
}

// SidecarSSSD defines the shared SSSD sidecar configuration for Slurm node pods.
type SidecarSSSD struct {
	// Sssd represents the sssd container configuration
	//
	// +kubebuilder:validation:Optional
	Sssd *NodeContainer `json:"sssd,omitempty"`

	// SSSDDebugLevel defines the SSSD debug verbosity level.
	// Lower values are suitable for production, higher values are intended for troubleshooting.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=0
	SSSDDebugLevel int32 `json:"sssdDebugLevel,omitempty"`

	// SSSDConfSecretRefName is the name of the Secret containing sssd.conf for the node and sssd sidecar containers.
	//
	// +kubebuilder:validation:Optional
	SSSDConfSecretRefName string `json:"sssdConfSecretRefName,omitempty"`

	// SSSDLdapCAConfigMapRefName is the name of the ConfigMap containing LDAP CA certificates for the sssd sidecar.
	//
	// +kubebuilder:validation:Optional
	SSSDLdapCAConfigMapRefName string `json:"sssdLdapCAConfigMapRefName,omitempty"`
}

// SlurmNodeLoginVolumes defines the volumes for the Slurm login node
type SlurmNodeLoginVolumes struct {
	// Jail represents the jail data volume configuration
	//
	// +kubebuilder:validation:Required
	Jail NodeVolume `json:"jail"`

	// JailSubMounts represents the sub-mount configurations within the jail volume
	//
	// +kubebuilder:validation:Optional
	JailSubMounts []NodeVolumeMount `json:"jailSubMounts,omitempty"`

	// CustomMounts represents the custom mount configurations
	//
	// +kubebuilder:validation:Optional
	CustomMounts []NodeVolumeMount `json:"customMounts,omitempty"`
}

// SlurmExporter defines the configuration for the Slurm exporter
type SlurmExporter struct {
	SlurmNode `json:",inline"`

	// It has to be set to true if Prometheus Operator is used
	//
	// +kubebuilder:default=false
	Enabled *bool `json:"enabled,omitempty"`

	// It references the PodMonitor configuration
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={jobLabel: "slurm-exporter", interval: "30s", scrapeTimeout: "20s"}
	PodMonitorConfig PodMonitorConfig `json:"podMonitorConfig,omitempty"`

	// Exporter represents the Slurm exporter daemon configuration
	//
	// +kubebuilder:deprecation:warning="The Exporter field is deprecated and will be removed in a future release"
	// +kubebuilder:validation:Optional
	Exporter ExporterContainer `json:"exporter,omitempty"`

	// Munge represents the Slurm munge configuration
	//
	// +kubebuilder:deprecation:warning="The Munge field is deprecated and will be removed in a future release"
	// +kubebuilder:validation:Optional
	Munge NodeContainer `json:"munge"`

	// Volumes represents the volume configurations for the controller node
	//
	// +kubebuilder:deprecation:warning="The Munge field is deprecated and will be removed in a future release"
	// +kubebuilder:validation:Optional
	Volumes SlurmExporterVolumes `json:"volumes"`

	// ExporterContainer represents the Soperator exporter container configuration
	//
	// +kubebuilder:validation:Optional
	ExporterContainer NodeContainer `json:"exporterContainer"`

	// CollectionInterval specifies how often to collect metrics from SLURM APIs
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="30s"
	CollectionInterval prometheusv1.Duration `json:"collectionInterval,omitempty"`

	// MaxCollectorInflight limits concurrent runs of the same exporter sub-collector.
	// A value greater than 1 allows overlapping runs for clusters loaded with jobs and nodes to avoid missing metrics,
	// while 1 keeps the safer default of one in-flight run per collector.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=1
	MaxCollectorInflight int32 `json:"maxCollectorInflight,omitempty"`

	// JobSource selects the Slurm API used for job collection.
	//
	// "controller" reads jobs from the Slurm controller API (default, current behavior).
	// "accounting" reads jobs from the Slurm accounting API (slurmdbd) and is intended for clusters where
	// the controller endpoint is overloaded.
	//
	// Note: the accounting source has known label-fidelity limitations (empty user_id, "None" job_state_reason
	// for pending jobs, collapsed pending array tasks). See docs/slurm-exporter.md "Known limitations of
	// the accounting source" for details.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=controller;accounting
	// +kubebuilder:default="controller"
	JobSource string `json:"jobSource,omitempty"`

	// AccountingJobsLookback sets the size of the time window queried from the accounting API:
	// [now − lookback, now + 5 min]. The +5 min skew tolerates clock drift between slurmrestd, slurmctld and slurmdbd.
	// Long-running jobs that started before the window are still included (sacct overlap semantics).
	// Only applied when JobSource is "accounting".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="1h"
	// +kubebuilder:validation:XValidation:rule="self.matches('[1-9]')",message="accountingJobsLookback must be greater than zero"
	AccountingJobsLookback prometheusv1.Duration `json:"accountingJobsLookback,omitempty"`

	// ServiceAccountName is the name of the ServiceAccount to use for exporter pods.
	// +kubebuilder:validation:Optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
}

// ExporterContainer defines the configuration for one of node containers
type ExporterContainer struct {
	NodeContainer `json:",inline"`

	// It references the PodTemplate with the Slurm Exporter configuration
	//
	// +kubebuilder:validation:Optional
	PodTemplateNameRef *string `json:"podTemplateNameRef,omitempty"`
}

// SlurmExporterVolumes define the volumes for the Slurm exporter node
type SlurmExporterVolumes struct {
	// Jail represents the jail data volume configuration
	//
	// +kubebuilder:validation:Required
	Jail NodeVolume `json:"jail"`
}

// SlurmNode represents the common configuration for a Slurm node.
type SlurmNode struct {
	// Size defines the number of node instances
	Size int32 `json:"size,omitempty"`

	// CustomInitContainers represent additional init containers that should be added to created Pods
	CustomInitContainers []corev1.Container `json:"customInitContainers,omitempty"`

	// K8sNodeFilterName defines the Kubernetes node filter name associated with the Slurm node.
	// Must correspond to the name of one of [K8sNodeFilter]
	//
	// +kubebuilder:validation:Required
	K8sNodeFilterName string `json:"k8sNodeFilterName"`

	// PriorityClass for Slurm node pods
	//
	// +kubebuilder:validation:Optional
	PriorityClass string `json:"priorityClass,omitempty"`

	// HostUsers controls if the pod containers can use the host user namespace
	//
	// +kubebuilder:validation:Optional
	HostUsers *bool `json:"hostUsers,omitempty"`
}

// NodeContainer defines the configuration for one of node containers
type NodeContainer struct {
	// Image defines the container image
	//
	// +kubebuilder:validation:Required
	Image string `json:"image"`

	// Command defines the entrypoint array for the container. Not executed within a shell.
	// The container image's ENTRYPOINT is used if this is not provided.
	//
	// +kubebuilder:validation:Optional
	Command []string `json:"command,omitempty"`

	// Args defines the arguments to the entrypoint (command).
	// The container image's CMD is used if this is not provided.
	//
	// +kubebuilder:validation:Optional
	Args []string `json:"args,omitempty"`

	// CustomEnv defines additional environment variables that should be set in the container.
	//
	// +kubebuilder:validation:Optional
	CustomEnv []corev1.EnvVar `json:"customEnv,omitempty"`

	// ImagePullPolicy defines the image pull policy
	//
	// +kubebuilder:validation:Enum=Always;Never;IfNotPresent
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="IfNotPresent"
	ImagePullPolicy corev1.PullPolicy `json:"imagePullPolicy,omitempty"`

	// ImagePullSecrets is a list of secret names in the same namespace used for pulling the container's image.
	//
	// +kubebuilder:validation:Optional
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// Port defines the port the container exposes
	//
	// +kubebuilder:validation:Optional
	Port int32 `json:"port,omitempty"`

	// Resources defines the [corev1.ResourceRequirements] for the container
	//
	// +kubebuilder:validation:Optional
	Resources corev1.ResourceList `json:"resources,omitempty"`

	// LivenessProbe defines the liveness probe for the container.
	//
	// +kubebuilder:validation:Optional
	LivenessProbe *corev1.Probe `json:"livenessProbe,omitempty"`

	// ReadinessProbe defines the readiness probe for the container.
	//
	// +kubebuilder:validation:Optional
	ReadinessProbe *corev1.Probe `json:"readinessProbe,omitempty"`

	// SecurityLimitsConfig represents multiline limits.conf
	// format of a string should be: '* <soft|hard> <item> <value>'
	// example: '* soft nofile 1024'
	//
	// +kubebuilder:validation:Optional
	SecurityLimitsConfig string `json:"securityLimitsConfig,omitempty"`

	// AppArmorProfile defines the AppArmor profile for the Slurm containers
	//
	// +kubebuilder:default="unconfined"
	// +kubebuilder:validation:Optional
	AppArmorProfile string `json:"appArmorProfile,omitempty"`

	// procMount denotes the type of proc mount to use for the containers.
	// The default value is Default which uses the container runtime defaults for
	// readonly paths and masked paths.
	// This requires the ProcMountType feature flag to be enabled.
	// Note that this field cannot be set when spec.os.name is windows.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=Default;Unmasked
	ProcMount corev1.ProcMountType `json:"procMount,omitempty"`
}

// NodeVolume defines the configuration for a node volume.
// Only one source type must be specified
type NodeVolume struct {
	// VolumeSourceName defines the name of the volume source.
	// Must correspond to the name of one of [VolumeSource]
	//
	// +kubebuilder:validation:Optional
	VolumeSourceName *string `json:"volumeSourceName,omitempty"`

	// VolumeClaimTemplateSpec defines the [corev1.PersistentVolumeClaim] template specification
	//
	// +kubebuilder:validation:Optional
	VolumeClaimTemplateSpec *corev1.PersistentVolumeClaimSpec `json:"volumeClaimTemplateSpec,omitempty"`
}

// NodeVolumeMount defines the configuration for a mount
type NodeVolumeMount struct {
	// Name defines the name of the mount
	//
	// +kubebuilder:validation:Required
	Name string `json:"name"`

	// MountPath defines the path where the mount is mounted
	//
	// +kubebuilder:validation:Required
	MountPath string `json:"mountPath"`

	// SubPath points to a specific entry inside the volume.
	// Corresponds to the subPath field in the K8s volumeMount structure.
	// See official docs for details: https://kubernetes.io/docs/concepts/storage/volumes/#using-subpath
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=""
	SubPath string `json:"subPath"`

	// ReadOnly defines whether the mount point should be read-only
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	ReadOnly bool `json:"readOnly"`

	// VolumeSourceName defines the name of the volume source for the mount.
	// Must correspond to the name of one of [VolumeSource]
	//
	// +kubebuilder:validation:Optional
	VolumeSourceName *string `json:"volumeSourceName"`

	// VolumeClaimTemplateSpec defines the [corev1.PersistentVolumeClaim] template specification
	//
	// +kubebuilder:validation:Optional
	VolumeClaimTemplateSpec *corev1.PersistentVolumeClaimSpec `json:"volumeClaimTemplateSpec,omitempty"`
}

// OpenMetrics configures slurmctld's native OpenMetrics endpoint and the
// Prometheus ServiceMonitor that scrapes it.
//
// PrivateData must NOT be set in slurm.conf or Slurm silently disables
// the metrics plugin.
type OpenMetrics struct {
	// Enabled gates both the slurm.conf MetricsType=metrics/openmetrics line
	// and the ServiceMonitor that scrapes the endpoint.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	Enabled *bool `json:"enabled,omitempty"`

	// ServiceMonitor configures the Prometheus ServiceMonitor scraping
	// slurmctld's OpenMetrics subendpoints.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={interval: "30s", scrapeTimeout: "28s"}
	ServiceMonitor OpenMetricsServiceMonitor `json:"serviceMonitor,omitempty"`
}

// OpenMetricsServiceMonitor configures the ServiceMonitor that scrapes
// slurmctld's native OpenMetrics endpoint. Relabel hooks are intentionally
// omitted: Slurm's native label set is fixed and small, and users who need
// to rewrite labels can do it Prometheus-side. The "job" label on scraped
// metrics defaults to the controller Service name.
type OpenMetricsServiceMonitor struct {
	// Interval for scraping metrics.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="30s"
	Interval prometheusv1.Duration `json:"interval,omitempty"`

	// ScrapeTimeout defines the timeout for scraping metrics.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="28s"
	ScrapeTimeout prometheusv1.Duration `json:"scrapeTimeout,omitempty"`

	// Endpoints lists which slurmctld OpenMetrics subendpoints to scrape.
	// An empty list means all five are scraped: jobs, jobs-users-accts, nodes,
	// partitions, scheduler.
	//
	// CARDINALITY WARNING: "jobs-users-accts" is unbounded — Slurm creates a
	// new series for every (user, account) that has ever submitted a job, and
	// those series stay around in Prometheus until they fall out of retention.
	// Slurm's docs (https://slurm.schedmd.com/metrics.html) explicitly say not
	// to send this endpoint to long-term storage. Drop it from this list if
	// your Prometheus / VictoriaMetrics setup is sensitive to high cardinality.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:items:Enum=jobs;jobs-users-accts;nodes;partitions;scheduler
	Endpoints []string `json:"endpoints,omitempty"`
}

// PodMonitorConfig defines a prometheus PodMonitor object.
type PodMonitorConfig struct {
	// JobLabel to add to the PodMonitor object. If not set, the default value is "slurm-exporter"
	//
	// +kubebuilder:validation:Optional +kubebuilder:default="slurm-exporter"
	JobLabel string `json:"jobLabel,omitempty"`
	// Interval for scraping metrics. 30s by default.
	//
	// +kubebuilder:validation:Optional
	Interval prometheusv1.Duration `json:"interval,omitempty"`
	// ScrapeTimeout defines the timeout for scraping metrics.
	//
	// +kubebuilder:validation:Optional
	ScrapeTimeout prometheusv1.Duration `json:"scrapeTimeout,omitempty"`
	// RelabelConfig allows dynamic rewriting of the label set for targets, alerts,
	//
	// +kubebuilder:validation:Optional
	RelabelConfig []prometheusv1.RelabelConfig `json:"relabelConfig,omitempty"`
	// `metricRelabelings` configures the relabeling rules to apply to the samples before ingestion.
	//
	// +kubebuilder:validation:Optional
	MetricRelabelConfigs []prometheusv1.RelabelConfig `json:"metricRelabelConfigs,omitempty"`
}

const (
	KindSlurmCluster = "SlurmCluster"

	ConditionClusterCommonAvailable            = "CommonAvailable"
	ConditionClusterControllersAvailable       = "ControllersAvailable"
	ConditionClusterLoginAvailable             = "LoginAvailable"
	ConditionClusterAccountingAvailable        = "AccountingAvailable"
	ConditionClusterSConfigControllerAvailable = "SConfigControllerAvailable"
	ConditionClusterPopulateJailMode           = "PopulateJailMode"
	ConditionClusterNodeSetRefsResolved        = "NodeSetRefsResolved"

	PhaseClusterPending = "Pending"
	// PhaseClusterReconciling
	// Deprecated
	PhaseClusterReconciling  = "Reconciling"
	PhaseClusterNotAvailable = "Not available"
	PhaseClusterAvailable    = "Available"
)

// SlurmClusterStatus defines the observed state of SlurmCluster
type SlurmClusterStatus struct {
	// +kubebuilder:validation:Optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// +kubebuilder:validation:Optional
	Phase *string `json:"phase,omitempty"`

	// ReadyLogin represents the number of ready login pods
	// +kubebuilder:validation:Optional
	ReadyLogin *int32 `json:"readyLogin,omitempty"`

	// ReadySConfigController represents the number of ready SConfigController pods
	// +kubebuilder:validation:Optional
	ReadySConfigController *int32 `json:"readySConfigController,omitempty"`
}

// SetCondition sets the given condition in the SlurmClusterStatus conditions slice.
// It initializes the conditions slice if it is nil.
// Returns true if the condition was added or updated, false otherwise.
func (s *SlurmClusterStatus) SetCondition(condition metav1.Condition) bool {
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

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status

// SlurmCluster is the Schema for the slurmclusters API
//
// +kubebuilder:printcolumn:name="Status",type=string,JSONPath=`.status.phase`,description="The phase of Slurm cluster creation."
// +kubebuilder:printcolumn:name="Controllers",type=string,JSONPath=`.status.conditions[?(@.type=="ControllersAvailable")].status`,description="Whether controllers are ready"
// +kubebuilder:printcolumn:name="Login",type=integer,JSONPath=`.status.readyLogin`,description="The number of ready login pods"
// +kubebuilder:printcolumn:name="SConfigCtrl",type=string,JSONPath=`.status.conditions[?(@.type=="SConfigControllerAvailable")].status`,description="Whether SConfigController is ready"
// +kubebuilder:printcolumn:name="Accounting",type=string,JSONPath=`.status.conditions[?(@.type=="AccountingAvailable")].status`,description="Whether accounting is ready"
type SlurmCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SlurmClusterSpec   `json:"spec,omitempty"`
	Status SlurmClusterStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// SlurmClusterList contains a list of SlurmCluster
type SlurmClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []SlurmCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&SlurmCluster{}, &SlurmClusterList{})
}

// SetDefaults sets default values for PluginConfigPyxis
func (p *PluginConfigPyxis) SetDefaults() {
	if p.Required == nil {
		p.Required = ptr.To(true)
	}
	if p.UseSquashfuse == nil {
		p.UseSquashfuse = ptr.To(false)
	}
}

// SetDefaults sets default values for PluginConfigNcclDebug
func (p *PluginConfigNcclDebug) SetDefaults() {
	if p.Enabled == nil {
		p.Enabled = ptr.To(false)
	}
}

// SetDefaults sets default values for PluginConfigNcclInspectorPreConf
func (p *PluginConfigNcclInspectorPreConf) SetDefaults() {
	if p.Required == nil {
		p.Required = ptr.To(false)
	}
	if p.Enabled == nil {
		p.Enabled = ptr.To(true)
	}
	if p.DumpVerbose == nil {
		p.DumpVerbose = ptr.To(false)
	}
}

// SetDefaults sets default values for SlurmExporter
func (s *SlurmExporter) SetDefaults() {
	if s.Enabled == nil {
		s.Enabled = ptr.To(false)
	}
	if s.JobSource == "" {
		s.JobSource = "controller"
	}
	if s.MaxCollectorInflight == 0 {
		s.MaxCollectorInflight = 1
	}
	if s.AccountingJobsLookback == "" {
		s.AccountingJobsLookback = "1h"
	}
}
