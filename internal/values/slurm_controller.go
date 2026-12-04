package values

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/naming"
)

// SlurmController contains the data needed to deploy and reconcile the Slurm Controllers
type SlurmController struct {
	K8sNodeFilterName             string
	CustomInitContainers          []corev1.Container
	HostUsers                     *bool
	TerminationGracePeriodSeconds int64
	Labels                        map[string]string
	Annotations                   map[string]string

	ContainerSlurmctld Container
	ContainerMunge     Container
	ContainerSSSD      *Container

	Service     Service
	StatefulSet StatefulSet
	DaemonSet   DaemonSet

	VolumeSpool             slurmv1.NodeVolume
	VolumeJail              slurmv1.NodeVolume
	CustomVolumeMounts      []slurmv1.NodeVolumeMount
	Maintenance             *consts.MaintenanceMode
	PriorityClass           string
	IsSSSDSecretDefault     bool
	SSSDConfSecretName      string
	SSSDLdapCAConfigMapName string

	ServiceAccountName string

	OpenMetrics slurmv1.OpenMetrics
}

func buildSlurmControllerFrom(clusterName, namePrefix string, maintenance *consts.MaintenanceMode, controller *slurmv1.SlurmNodeController) SlurmController {
	// Controller always has 1 replica
	statefulSet := buildStatefulSetWithMaxUnavailableFrom(
		naming.BuildStatefulSetName(consts.ComponentTypeController, namePrefix),
		consts.SingleReplicas,
		nil,
	)

	daemonSet := buildDaemonSetFrom(
		naming.BuildDaemonSetName(consts.ComponentTypeController, namePrefix),
	)

	sssdConfSecretName := controller.SSSDConfSecretRefName
	isSSSDSecretDefault := sssdConfSecretName == ""
	if isSSSDSecretDefault {
		sssdConfSecretName = naming.BuildSecretSSSDConfName(clusterName)
	}

	res := SlurmController{
		K8sNodeFilterName:             controller.K8sNodeFilterName,
		CustomInitContainers:          controller.CustomInitContainers,
		HostUsers:                     controller.HostUsers,
		TerminationGracePeriodSeconds: ptr.Deref(controller.TerminationGracePeriodSeconds, 120),
		ContainerSlurmctld: buildContainerFrom(
			controller.Slurmctld,
			consts.ContainerNameSlurmctld,
		),
		ContainerMunge: buildContainerFrom(
			controller.Munge,
			consts.ContainerNameMunge,
		),
		SSSDConfSecretName:      sssdConfSecretName,
		SSSDLdapCAConfigMapName: controller.SSSDLdapCAConfigMapRefName,
		IsSSSDSecretDefault:     isSSSDSecretDefault,
		Service:                 buildServiceFrom(naming.BuildServiceName(consts.ComponentTypeController, clusterName)),
		StatefulSet:             statefulSet,
		DaemonSet:               daemonSet,
		VolumeSpool:             *controller.Volumes.Spool.DeepCopy(),
		VolumeJail:              *controller.Volumes.Jail.DeepCopy(),
		Maintenance:             maintenance,
		PriorityClass:           controller.PriorityClass,
		ServiceAccountName:      controller.ServiceAccountName,
		OpenMetrics:             controller.OpenMetrics,
	}

	if controller.Sssd != nil {
		containerSSSD := buildContainerFrom(
			*controller.Sssd,
			consts.ContainerNameSSSD,
		)
		containerSSSD.SSSDDebugLevel = controller.SSSDDebugLevel
		res.ContainerSSSD = &containerSSSD
	}

	for _, customVolumeMount := range controller.Volumes.CustomMounts {
		customMount := *customVolumeMount.DeepCopy()
		res.CustomVolumeMounts = append(res.CustomVolumeMounts, customMount)
	}

	return res
}
