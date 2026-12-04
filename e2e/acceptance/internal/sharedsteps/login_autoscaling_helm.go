package sharedsteps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	loginAutoscalingParentRelease = "soperator-fluxcd"
	loginAutoscalingChildRelease  = "flux-system-soperator-fluxcd-slurm-cluster"
)

type loginHelmRelease struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		Suspend bool           `json:"suspend"`
		Values  map[string]any `json:"values"`
	} `json:"spec"`
	Status helmReleaseStatusRef `json:"status"`
}

func (s *LoginAutoscaling) loginHelmRelease(ctx context.Context, name string) (loginHelmRelease, bool, error) {
	var release loginHelmRelease

	output, err := s.runtime.Kubectl().RunWithDefaultRetry(ctx, "get", "helmreleases.helm.toolkit.fluxcd.io", name,
		"-n", clusterCreationHelmNamespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return release, false, fmt.Errorf("get login HelmRelease %s: %w", name, err)
	}

	if strings.TrimSpace(output) == "" {
		return release, false, nil
	}

	if err := json.Unmarshal([]byte(output), &release); err != nil {
		return release, false, fmt.Errorf("decode login HelmRelease %s: %w", name, err)
	}

	return release, true, nil
}

func loginHelmReleaseReady(release loginHelmRelease) error {
	ready := findMetaCondition(release.Status.Conditions, "Ready")
	if release.Spec.Suspend || ready == nil || ready.Status != metav1.ConditionTrue ||
		ready.ObservedGeneration != release.Metadata.Generation {
		return fmt.Errorf("login HelmRelease %s generation=%d suspended=%t Ready=%+v",
			release.Metadata.Name, release.Metadata.Generation, release.Spec.Suspend, ready)
	}
	return nil
}

func (s *LoginAutoscaling) updateLoginHelmValues(ctx context.Context, size int32, enabled, restore bool) error {
	var permanentErr error

	condition := func(attemptCtx context.Context) (bool, error) {
		release, exists, err := s.loginHelmRelease(attemptCtx, loginAutoscalingParentRelease)
		if err != nil {
			return false, err
		}
		if !exists {
			return false, fmt.Errorf("login HelmRelease %s does not exist", loginAutoscalingParentRelease)
		}
		if release.Spec.Suspend {
			permanentErr = fmt.Errorf("login HelmRelease %s is suspended", release.Metadata.Name)
			return true, nil
		}

		before, err := json.Marshal(release.Spec.Values)
		if err != nil {
			permanentErr = fmt.Errorf("marshal current login Helm values: %w", err)
			return true, nil
		}

		values := release.Spec.Values
		if values == nil {
			values = make(map[string]any)
		}

		valuesKey := "values"
		if strings.HasPrefix(s.info.TargetSoperatorVersion, "5.0.") {
			valuesKey = "overrideValues"
		}
		sizePath := []string{"slurmCluster", valuesKey, "slurmNodes", "login", "size"}
		enabledPath := []string{"slurmCluster", valuesKey, "slurmNodes", "login", "autoscaling", "enabled"}
		if restore {
			restoreLoginHelmValue(values, s.initialHelmValues, sizePath)
			restoreLoginHelmValue(values, s.initialHelmValues, enabledPath)
			if len(values) == 0 && s.initialHelmValues == nil {
				values = nil
			}
		} else {
			setLoginHelmValue(values, sizePath, size)
			setLoginHelmValue(values, enabledPath, enabled)
		}

		after, err := json.Marshal(values)
		if err != nil {
			permanentErr = fmt.Errorf("marshal desired login Helm values: %w", err)
			return true, nil
		}
		// A lost patch response may still have applied the desired values.
		if bytes.Equal(before, after) {
			return true, nil
		}

		// Rebuild from each fresh GET so retries preserve concurrent value edits.
		patch := []map[string]any{
			{"op": "test", "path": "/metadata/resourceVersion", "value": release.Metadata.ResourceVersion},
			{"op": "add", "path": "/spec/values", "value": values},
		}
		if values == nil {
			patch[1] = map[string]any{"op": "remove", "path": "/spec/values"}
		}

		data, err := json.Marshal(patch)
		if err != nil {
			permanentErr = fmt.Errorf("marshal login Helm values patch: %w", err)
			return true, nil
		}

		if _, err := s.runtime.Kubectl().Run(attemptCtx, "patch", "helmreleases.helm.toolkit.fluxcd.io",
			loginAutoscalingParentRelease, "-n", clusterCreationHelmNamespace, "--type=json", "-p", string(data)); err != nil {
			return false, fmt.Errorf("patch login Helm values: %w", err)
		}

		return true, nil
	}

	err := s.runtime.WaitFor(ctx, "update login Helm values",
		framework.DefaultRetryAttempts*framework.DefaultRetryDelay, framework.DefaultRetryDelay,
		condition,
	)
	if err != nil {
		return err
	}

	if permanentErr != nil {
		return permanentErr
	}

	for _, name := range []string{loginAutoscalingParentRelease, loginAutoscalingChildRelease} {
		if err := s.runtime.WaitFor(ctx, "ready login HelmRelease "+name,
			loginAutoscalingTimeout, framework.DefaultPollInterval,
			func(waitCtx context.Context) (bool, error) {
				current, exists, err := s.loginHelmRelease(waitCtx, name)
				if err != nil {
					return false, err
				}
				if !exists {
					return false, fmt.Errorf("login HelmRelease %s does not exist", name)
				}
				err = loginHelmReleaseReady(current)
				return err == nil, err
			}); err != nil {
			return err
		}
	}
	return s.waitForLoginConfig(ctx, size, enabled)
}

func setLoginHelmValue(values map[string]any, path []string, value any) {
	for _, key := range path[:len(path)-1] {
		next, _ := values[key].(map[string]any)
		if next == nil {
			next = make(map[string]any)
			values[key] = next
		}
		values = next
	}
	values[path[len(path)-1]] = value
}

func restoreLoginHelmValue(current, original map[string]any, path []string) {
	key := path[0]
	value, existed := original[key]
	if len(path) == 1 {
		if existed {
			current[key] = value
		} else {
			delete(current, key)
		}
		return
	}
	child, ok := current[key].(map[string]any)
	if !ok {
		return
	}
	originalChild, _ := value.(map[string]any)
	restoreLoginHelmValue(child, originalChild, path[1:])
	if len(child) == 0 {
		if !existed {
			delete(current, key)
		} else if value == nil {
			current[key] = nil
		}
	}
}

func (s *LoginAutoscaling) waitForLoginConfig(ctx context.Context, size int32, enabled bool) error {
	return s.runtime.WaitFor(ctx, "SlurmCluster login configuration from Helm",
		loginAutoscalingTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			var cluster kubeobjects.SlurmCluster
			if err := s.kubectl.GetJSON(waitCtx, &cluster, "get", "slurmcluster", s.info.SlurmClusterName,
				"-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
				return false, err
			}
			err := s.validateLoginAutoscalingConfig(cluster, size, enabled)
			return err == nil, err
		})
}

func (s *LoginAutoscaling) validateLoginAutoscalingConfig(cluster kubeobjects.SlurmCluster, size int32, enabled bool) error {
	login := cluster.Spec.SlurmNodes.Login
	var autoscaling struct {
		Enabled   *bool `json:"enabled"`
		Min       int32 `json:"minReplicas"`
		Max       int32 `json:"maxReplicas"`
		TargetCPU int32 `json:"targetCPUUtilizationPercentage"`
	}
	if err := json.Unmarshal(login.Autoscaling, &autoscaling); err != nil {
		return fmt.Errorf("decode login autoscaling configuration: %w", err)
	}
	if login.Size != size || autoscaling.Enabled == nil || *autoscaling.Enabled != enabled ||
		autoscaling.Min != s.initialSize || autoscaling.Max != s.maxReplicas || autoscaling.TargetCPU != loginAutoscalingTargetCPU {
		return fmt.Errorf("login size=%d autoscaling=%s; expected size=%d enabled=%t min=%d max=%d CPU=%d",
			login.Size, login.Autoscaling, size, enabled, s.initialSize, s.maxReplicas, loginAutoscalingTargetCPU)
	}
	return nil
}
