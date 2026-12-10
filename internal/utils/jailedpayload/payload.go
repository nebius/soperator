// Package jailedpayload renders the files a JailedConfig writes into the jail and fingerprints them.
package jailedpayload

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"

	corev1 "k8s.io/api/core/v1"

	"nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
)

// File is one file of the payload: its contents and permission bits.
type File struct {
	Data []byte
	Mode int32
}

// Make renders the payload of a JailedConfig, keyed by absolute path inside the jail. It mirrors
// how Kubernetes projects a ConfigMap volume: with no items every key becomes a file under its own
// name, otherwise only the listed keys are rendered at their paths. An error means the spec is
// invalid, not that the ConfigMap is temporarily out of sync.
// See https://github.com/kubernetes/kubernetes/blob/b266ac2c3e42c2c4843f81e20213d2b2f43e450a/pkg/volume/configmap/configmap.go
func Make(spec *v1alpha1.JailedConfigSpec, configMap *corev1.ConfigMap) (map[string]File, error) {
	defaultMode := v1alpha1.DefaultMode
	if spec.DefaultMode != nil {
		defaultMode = *spec.DefaultMode
	}

	payload := make(map[string]File, len(configMap.Data)+len(configMap.BinaryData))
	if len(spec.Items) == 0 {
		for name, data := range configMap.Data {
			payload[name] = File{Data: []byte(data), Mode: defaultMode}
		}
		for name, data := range configMap.BinaryData {
			payload[name] = File{Data: data, Mode: defaultMode}
		}
	} else {
		for _, item := range spec.Items {
			var file File
			if stringData, ok := configMap.Data[item.Key]; ok {
				file.Data = []byte(stringData)
			} else if binaryData, ok := configMap.BinaryData[item.Key]; ok {
				file.Data = binaryData
			} else {
				return nil, fmt.Errorf("JailedConfig items references non-existent config key: %s", item.Key)
			}
			file.Mode = defaultMode
			if item.Mode != nil {
				file.Mode = *item.Mode
			}
			payload[item.Path] = file
		}
	}

	// Relative paths are a spec issue; path traversals, symlinks and permissions are left to the writer
	for path := range payload {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("invalid config path %q: must be absolute", path)
		}
	}
	return payload, nil
}

// Hash fingerprints what would be written to the jail for a JailedConfig. It covers the rendered
// payload rather than the ConfigMap alone, so changes to spec.Items or defaultMode count as changes
// too.
func Hash(payload map[string]File) string {
	paths := make([]string, 0, len(payload))
	for path := range payload {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	hash := sha256.New()
	for _, path := range paths {
		fmt.Fprintf(hash, "%s\x00%d\x00%d\x00", path, payload[path].Mode, len(payload[path].Data))
		hash.Write(payload[path].Data)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// ReconfigureKeys are the reconfigure keys a ConfigMap carries in its annotations. A key is opaque:
// only whether it differs from the one recorded at the last reconfigure matters.
type ReconfigureKeys struct {
	// Immediate asks for a reconfigure at once when it changes.
	Immediate string
	// Deferred asks for a reconfigure after the quiet window when it changes.
	Deferred string
}

// ReconfigureKeysOf reads the reconfigure keys of a ConfigMap.
func ReconfigureKeysOf(configMap *corev1.ConfigMap) ReconfigureKeys {
	return ReconfigureKeys{
		Immediate: configMap.Annotations[consts.AnnotationReconfigureImmediateKey],
		Deferred:  configMap.Annotations[consts.AnnotationReconfigureDeferredKey],
	}
}

// Next is a new reconfigure key for content with the given content key. It is derived from the
// content and from both current keys, so a key never takes a value it had before, also when the
// content returns to an earlier version. A retried write derives the same key.
func (k ReconfigureKeys) Next(contentKey string) string {
	hash := sha256.New()
	fmt.Fprintf(hash, "%s\x00%s\x00%s", contentKey, k.Immediate, k.Deferred)
	return hex.EncodeToString(hash.Sum(nil))
}

// ApplyTo writes the non-empty keys to the ConfigMap annotations.
func (k ReconfigureKeys) ApplyTo(configMap *corev1.ConfigMap) {
	if k.Immediate == "" && k.Deferred == "" {
		return
	}
	if configMap.Annotations == nil {
		configMap.Annotations = make(map[string]string, 2)
	}
	if k.Immediate != "" {
		configMap.Annotations[consts.AnnotationReconfigureImmediateKey] = k.Immediate
	}
	if k.Deferred != "" {
		configMap.Annotations[consts.AnnotationReconfigureDeferredKey] = k.Deferred
	}
}

// ContentKey is a reconfigure key that changes whenever the ConfigMap content does.
func ContentKey(configMap *corev1.ConfigMap) string {
	names := make([]string, 0, len(configMap.Data)+len(configMap.BinaryData))
	for name := range configMap.Data {
		names = append(names, name)
	}
	for name := range configMap.BinaryData {
		names = append(names, name)
	}
	sort.Strings(names)

	hash := sha256.New()
	for _, name := range names {
		data, isString := configMap.Data[name]
		content := []byte(data)
		if !isString {
			content = configMap.BinaryData[name]
		}
		fmt.Fprintf(hash, "%s\x00%d\x00", name, len(content))
		hash.Write(content)
	}
	return hex.EncodeToString(hash.Sum(nil))
}
