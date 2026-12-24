package worker

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/naming"
	"nebius.ai/slurm-operator/internal/render/common"
	"nebius.ai/slurm-operator/internal/values"
)

// region Volumes & claims
func renderVolumesAndClaimTemplateSpecsForNodeSet(
	nodeSet *values.SlurmNodeSet,
	secrets *slurmv1.Secrets,
) (volumes []corev1.Volume, pvcTemplateSpecs []values.PVCTemplateSpec, err error) {
	volumes = []corev1.Volume{
		common.RenderVolumeMungeKey(nodeSet.ParentalCluster.Name),
		common.RenderVolumeMungeSocket(),
		renderVolumeRuntime(),
		common.RenderVolumeSecurityLimitsForNodeSet(nodeSet.ParentalCluster.Name, nodeSet.Name),
		common.RenderVolumeSshdKeys(secrets.SshdKeysName),
		common.RenderVolumeSshdRootKeys(nodeSet.ParentalCluster.Name),
		common.RenderVolumeInMemory(nodeSet.ContainerSlurmd.Resources.Memory()),
		common.RenderVolumeTmpDisk(),
		renderVolumeBoot(),
		renderVolumeHostLogJournal(),
		renderVolumeSoperatorOutputs(),
		renderVolumeSharedMemory(nodeSet.ContainerSlurmd.Resources.Memory()),
		renderVolumeSysctl(nodeSet.ParentalCluster.Name),
	}
	if nodeSet.SupervisorDConfigMapName != "" {
		volumes = append(volumes, renderSupervisordConfigMap(nodeSet.SupervisorDConfigMapName))
	}
	volumes = append(volumes, renderVolumeSshdConfigs(nodeSet.SSHDConfigMapName))
	volumes = append(volumes, renderVolumePAMSlurmAdopt(nodeSet.ParentalCluster.Name))
	if nodeSet.ContainerSSSD != nil {
		volumes = append(volumes,
			common.RenderVolumeSSSDSocket(),
			common.RenderVolumeSSSDConf(nodeSet.SSSDConfSecretName),
		)
		if nodeSet.SSSDLdapCAConfigMapName != "" {
			volumes = append(volumes, common.RenderVolumeSSSDLdapCA(nodeSet.SSSDLdapCAConfigMapName))
		}
	}
	if nodeSet.GPU.Enabled {
		volumes = append(volumes, renderVolumeNvidia(), renderVolumeNvidiaPersistenced())
		volumes = append(volumes, common.RenderVolumesNvidiaIMEX()...)
	}

	// region Worker Spool
	volumes = append(volumes,
		corev1.Volume{
			Name:         common.RenderVolumeNameSpool(consts.ComponentTypeWorker),
			VolumeSource: nodeSet.VolumeSpool,
		},
	)
	// endregion Worker Spool

	// region Jail
	volumes = append(volumes,
		corev1.Volume{
			Name:         consts.VolumeNameJail,
			VolumeSource: nodeSet.VolumeJail,
		},
	)
	// endregion Jail

	// region Jail sub-mounts
	for _, subMount := range nodeSet.JailSubMounts {
		if v, s, err := common.AddVolumeOrSpecVanilla(subMount.Name, subMount.VolumeSource, subMount.VolumeClaimTemplateSpec); err != nil {
			return nil, nil, err
		} else {
			volumes = append(volumes, v...)
			pvcTemplateSpecs = append(pvcTemplateSpecs, s...)
		}
	}
	// endregion Jail sub-mounts

	// region Custom mounts
	for _, customMount := range nodeSet.CustomVolumeMounts {
		if v, s, err := common.AddVolumeOrSpecVanilla(customMount.Name, customMount.VolumeSource, customMount.VolumeClaimTemplateSpec); err != nil {
			return nil, nil, err
		} else {
			volumes = append(volumes, v...)
			pvcTemplateSpecs = append(pvcTemplateSpecs, s...)
		}
	}
	// endregion Custom mounts

	return volumes, pvcTemplateSpecs, nil
}

func renderSupervisordConfigMap(name string) corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameSupervisordConfigMap,
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: name,
				},
				DefaultMode: new(common.DefaultFileMode),
			},
		},
	}
}

func renderVolumeRuntime() corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameRuntime,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{},
		},
	}
}

func renderVolumeHostLogJournal() corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameHostLogJournal,
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: consts.VolumeHostPathJournal,
				Type: new(corev1.HostPathType("")),
			},
		},
	}
}

// renderVolumeSoperatorOutputs renders [corev1.Volume] backed by the worker boot disk
// for node-local Soperator log outputs, bound into the jail at /opt/soperator-outputs/local
func renderVolumeSoperatorOutputs() corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameSoperatorOutputs,
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: consts.VolumeHostPathSoperatorOutputs,
				Type: new(corev1.HostPathDirectoryOrCreate),
			},
		},
	}
}

// endregion Volumes & claims

// region Nvidia

// renderVolumeNvidia renders [corev1.Volume] containing nvidia contents
func renderVolumeNvidia() corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameNvidia,
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: consts.VolumeMountPathNvidia,
				Type: new(corev1.HostPathType("")),
			},
		},
	}
}

// renderVolumeMountNvidia renders [corev1.VolumeMount] defining the mounting path for nvidia
func renderVolumeMountNvidia() corev1.VolumeMount {
	return corev1.VolumeMount{
		Name:             consts.VolumeNameNvidia,
		MountPath:        consts.VolumeMountPathNvidia,
		MountPropagation: new(corev1.MountPropagationHostToContainer),
	}
}

// renderVolumeNvidiaPersistenced renders [corev1.Volume] containing the runtime directory of nvidia-persistenced.
//
// The NVIDIA container runtime injects only the socket file, and that mount goes stale when the daemon recreates its
// socket. When the directory comes from the host, the kernel drops the injected mount as soon as the host deletes the
// old socket, and the new one is visible through the directory. The host must keep the directory across restarts.
func renderVolumeNvidiaPersistenced() corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameNvidiaPersistenced,
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: consts.VolumeMountPathNvidiaPersistenced,
				Type: new(corev1.HostPathDirectoryOrCreate),
			},
		},
	}
}

// renderVolumeMountNvidiaPersistenced renders [corev1.VolumeMount] for the runtime directory of nvidia-persistenced.
// It is writable because the container runtime creates the socket mountpoint in it when the driver runs in a container
// and the host directory is empty. (i.e. on driverless clusters)
func renderVolumeMountNvidiaPersistenced() corev1.VolumeMount {
	return corev1.VolumeMount{
		Name:      consts.VolumeNameNvidiaPersistenced,
		MountPath: consts.VolumeMountPathNvidiaPersistenced,
	}
}

// endregion Nvidia

// region Boot

// renderVolumeBoot renders [corev1.Volume] containing boot contents
func renderVolumeBoot() corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameBoot,
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: consts.VolumeMountPathBoot,
				Type: new(corev1.HostPathType("")),
			},
		},
	}
}

// renderVolumeMountBoot renders [corev1.VolumeMount] defining the mounting path for boot
func renderVolumeMountBoot() corev1.VolumeMount {
	return corev1.VolumeMount{
		Name:             consts.VolumeNameBoot,
		MountPath:        consts.VolumeMountPathBoot,
		MountPropagation: new(corev1.MountPropagationHostToContainer),
	}
}

func renderVolumeMountHostLogJournal() corev1.VolumeMount {
	return corev1.VolumeMount{
		Name:      consts.VolumeNameHostLogJournal,
		MountPath: consts.VolumeMountPathHostLogJournal,
		ReadOnly:  true,
	}
}

func renderVolumeMountSoperatorOutputs() corev1.VolumeMount {
	return corev1.VolumeMount{
		Name:      consts.VolumeNameSoperatorOutputs,
		MountPath: consts.VolumeMountPathSoperatorOutputs,
	}
}

// endregion Boot

// region Shared memory

// renderVolumeSharedMemory renders [corev1.Volume] containing shared memory contents
func renderVolumeSharedMemory(sizeSharedMemory *resource.Quantity) corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameSharedMemory,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{
				Medium:    corev1.StorageMediumMemory,
				SizeLimit: sizeSharedMemory,
			},
		},
	}
}

// renderVolumeMountSharedMemory renders [corev1.VolumeMount] defining the mounting path for shared memory
func renderVolumeMountSharedMemory() corev1.VolumeMount {
	return corev1.VolumeMount{
		Name:      consts.VolumeNameSharedMemory,
		MountPath: consts.VolumeMountPathSharedMemory,
	}
}

// endregion Shared memory

// region Sysctl

// renderVolumeSysctl renders [corev1.Volume] containing sysctl config contents
func renderVolumeSysctl(clusterName string) corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameSysctl,
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: naming.BuildConfigMapSysctlName(clusterName),
				},
				DefaultMode: new(common.DefaultFileMode),
			},
		},
	}
}

// renderVolumeMountSysctl renders [corev1.VolumeMount] defining the mounting path for sysctl config
func renderVolumeMountSysctl() corev1.VolumeMount {
	return corev1.VolumeMount{
		Name:      consts.VolumeNameSysctl,
		MountPath: consts.VolumeMountPathSysctl,
		SubPath:   consts.VolumeMountSubPathSysctl,
	}
}

// endregion Sysctl

// region configs

// RenderVolumeSshdConfigs renders [corev1.Volume] containing SSHD configs contents
func renderVolumeSshdConfigs(sshdConfigMapName string) corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNameSSHDConfigsWorker,
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: sshdConfigMapName,
				},
				DefaultMode: new(common.DefaultFileMode),
			},
		},
	}
}

// RenderVolumeMountSshdConfigs renders [corev1.VolumeMount] defining the mounting path for SSHD configs
func renderVolumeMountSshdConfigs() corev1.VolumeMount {
	return corev1.VolumeMount{
		Name:      consts.VolumeNameSSHDConfigsWorker,
		MountPath: consts.VolumeMountPathSSHConfigs,
		ReadOnly:  true,
	}
}

func renderVolumePAMSlurmAdopt(clusterName string) corev1.Volume {
	return corev1.Volume{
		Name: consts.VolumeNamePAMSlurmAdopt,
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: naming.BuildConfigMapPAMSlurmAdoptName(clusterName),
				},
				DefaultMode: new(common.DefaultFileMode),
			},
		},
	}
}

// endregion configs
