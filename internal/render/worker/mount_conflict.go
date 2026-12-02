package worker

import (
	"path"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/values"
)

// DropInMemoryJailSubMounts removes jail sub-mounts at /mnt/memory, together with their volumes, and returns them.
// Soperator always mounts its own memory-backed volume there, and Kubernetes rejects a pod template with duplicate
// mount paths. Managed Soperator requests such a jail sub-mount for the memory disk its web console adds by default.
func DropInMemoryJailSubMounts(nodeSet *values.SlurmNodeSet) []slurmv1alpha1.NodeVolumeMount {
	var kept, dropped []slurmv1alpha1.NodeVolumeMount
	for _, subMount := range nodeSet.JailSubMounts {
		if path.Join(consts.VolumeMountPathJailUpper, subMount.MountPath) == consts.VolumeMountPathInMemorySubmount {
			dropped = append(dropped, subMount)
			continue
		}
		kept = append(kept, subMount)
	}
	nodeSet.JailSubMounts = kept
	return dropped
}
