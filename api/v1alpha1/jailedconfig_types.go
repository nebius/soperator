/*
Copyright 2025 Nebius B.V.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	DefaultMode int32 = 0o644
)

// ConfigMapReference holds a reference to v1.ConfigMap
// There's no Namespace field because JailedConfig and ConfigMap must be in same namespace
type ConfigMapReference struct {
	// `name` is the name of the ConfigMap.
	// +required
	Name string `json:"name"`
}

// JailedConfigSpec defines the desired state of JailedConfig
// It is mostly same as corev1.ConfigMapVolumeSource, except it _requires_ absolute paths in `Items`,
// because there's no `VolumeMount` analog here, only `Volume`
type JailedConfigSpec struct {
	// Reference to ConfigMap to read content from
	// This does not use corev1.ObjectReference, because ObjectReference itself so:
	// > Instead of using this type, create a locally provided and used type that is well-focused on your reference.
	// +required
	ConfigMap ConfigMapReference `json:"configMap,omitempty"`

	// If unspecified, each key-value pair in the Data field of the referenced
	// ConfigMap will be materialized as a file whose name is the
	// key and content is the value. If specified, the listed keys will be
	// materialized into the specified paths, and unlisted keys will not be
	// present. If a key is specified which is not present in the ConfigMap,
	// the jailed config setup will error. Paths must be
	// absolute and may not contain the '.' or '..' segments
	// +optional
	// +listType=atomic
	Items []corev1.KeyToPath `json:"items,omitempty"`

	// defaultMode is optional: mode bits used to set permissions on created files by default.
	// Must be an octal value between 0000 and 0777 or a decimal value between 0 and 511.
	// YAML accepts both octal and decimal values, JSON requires decimal values for mode bits.
	// Defaults to 0644.
	// +optional
	DefaultMode *int32 `json:"defaultMode,omitempty"`
}

type JailedConfigConditionType string

const (
	// FilesWritten indicates whether all files from this config were written to jail
	FilesWritten JailedConfigConditionType = "FilesWritten"
	// Reconfigured indicates whether Slurm has re-read the files of this config. It is True when no
	// reconfigure is owed: the reconfigure keys of the ConfigMap match the ones in the status, or the
	// ConfigMap carries no keys.
	Reconfigured JailedConfigConditionType = "Reconfigured"

	// ReasonSuccess means that something was done successfully
	ReasonSuccess = "Success"
	// ReasonNotFound means that something was not found
	ReasonNotFound = "NotFound"
	// ReasonNotRequested means that the ConfigMap carries no reconfigure keys
	ReasonNotRequested = "NotRequested"
	// ReasonDeferred means that a reconfigure waits for the quiet window
	ReasonDeferred = "Deferred"
	// ReasonFailed means that a reconfigure was attempted and failed
	ReasonFailed = "Failed"
	// ReasonInProgress means that a reconfigure was started and has not finished yet
	ReasonInProgress = "InProgress"
	// ReasonNodesNotRestarted means that slurmctld re-read the files, but slurmd did not restart on
	// every node in time
	ReasonNodesNotRestarted = "NodesNotRestarted"
)

// ReconfiguredState is what the last successful Slurm reconfigure covered for this config.
type ReconfiguredState struct {
	// ImmediateKey is the immediate reconfigure key the ConfigMap carried when Slurm last re-read
	// the files.
	// +optional
	ImmediateKey string `json:"immediateKey,omitempty"`

	// DeferredKey is the deferred reconfigure key the ConfigMap carried when Slurm last re-read
	// the files.
	// +optional
	DeferredKey string `json:"deferredKey,omitempty"`

	// Time is when that reconfigure finished.
	// +optional
	Time *metav1.Time `json:"time,omitempty"`
}

// PendingReconfigure is a reconfigure that waits for the quiet window.
type PendingReconfigure struct {
	// DeferredKey is the deferred reconfigure key the wait is for.
	DeferredKey string `json:"deferredKey"`

	// Since is when the reconfigure first became due.
	Since metav1.Time `json:"since"`

	// LastChange is when the deferred key last changed.
	LastChange metav1.Time `json:"lastChange"`
}

// JailedConfigStatus defines the observed state of JailedConfig.
type JailedConfigStatus struct {
	// AppliedHash fingerprints the payload last written to the jail.
	// +optional
	AppliedHash string `json:"appliedHash,omitempty"`

	// Reconfigured holds the reconfigure keys Slurm last re-read the files with. A reconfigure is
	// owed while the keys on the ConfigMap differ from these. While a reconfigure runs, it holds only
	// the time the reconfigure started: an attempt that is cut short then still owes one.
	// +optional
	Reconfigured *ReconfiguredState `json:"reconfigured,omitempty"`

	// PendingReconfigure is set while a deferred reconfigure waits for the quiet window.
	// +optional
	PendingReconfigure *PendingReconfigure `json:"pendingReconfigure,omitempty"`

	// Current state of jailed config
	// +optional
	// +patchMergeKey=type
	// +patchStrategy=merge
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchMergeKey:"type" patchStrategy:"merge"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Files Written",type="string",JSONPath=".status.conditions[?(@.type=='FilesWritten')].reason",description="Status of files writing"
// +kubebuilder:printcolumn:name="Reconfiguration Status",type="string",JSONPath=".status.conditions[?(@.type=='Reconfigured')].reason",description="Status of reconfiguration"
// +kubebuilder:printcolumn:name="Jailed Path",type="string",JSONPath=".spec.items[0].path",description="Path of the first item"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// JailedConfig is the Schema for the jailedconfigs API
type JailedConfig struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// spec defines the desired state of JailedConfig
	// +required
	Spec JailedConfigSpec `json:"spec"`

	// status defines the observed state of JailedConfig
	// +optional
	Status JailedConfigStatus `json:"status,omitempty,omitzero"`
}

// +kubebuilder:object:root=true

// JailedConfigList contains a list of JailedConfig
type JailedConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []JailedConfig `json:"items"`
}

func init() {
	SchemeBuilder.Register(&JailedConfig{}, &JailedConfigList{})
}
