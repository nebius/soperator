package sharedsteps

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cucumber/godog"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	vmStackChart = "victoria-metrics-k8s-stack"
	vmStackPoll  = 5 * time.Second
	vmStackWait  = 2 * time.Minute
	vmAgentName  = "vmagent"
)

type observationList[T any] struct {
	Items []T `json:"items"`
}

type vmChartRelease struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		Chart struct {
			Spec struct {
				Chart string `json:"chart"`
			} `json:"spec"`
		} `json:"chart"`
		ReleaseName     string          `json:"releaseName"`
		TargetNamespace string          `json:"targetNamespace"`
		Values          json.RawMessage `json:"values"`
		ValuesFrom      []struct {
			Kind       string `json:"kind"`
			Name       string `json:"name"`
			ValuesKey  string `json:"valuesKey"`
			TargetPath string `json:"targetPath"`
			Optional   bool   `json:"optional"`
		} `json:"valuesFrom"`
	} `json:"spec"`
}

type vmStackFlags struct {
	Observability struct {
		Enabled *bool `json:"enabled" yaml:"enabled"`
		VMStack struct {
			Enabled *bool `json:"enabled" yaml:"enabled"`
		} `json:"vmStack" yaml:"vmStack"`
	} `json:"observability" yaml:"observability"`
}

func (s *Observability) vmStackDisabled(ctx context.Context, parent vmChartRelease) (bool, error) {
	var values vmStackFlags
	for _, ref := range parent.Spec.ValuesFrom {
		// A referenced Secret or targetPath may change the result. Skipping
		// requires explicit evidence that observability was disabled.
		if ref.Kind != "ConfigMap" || ref.TargetPath != "" {
			return false, nil
		}
		args := []string{"get", "configmap", ref.Name, "-n", parent.Metadata.Namespace, "-o", "json"}
		if ref.Optional {
			args = append(args, "--ignore-not-found")
		}
		raw, err := s.runtime.Kubectl().Run(ctx, args...)
		if err != nil {
			return false, fmt.Errorf("read VMStack profile ConfigMap %s: %w", ref.Name, err)
		}
		if strings.TrimSpace(raw) == "" && ref.Optional {
			continue
		}
		var cm corev1.ConfigMap
		if err := json.Unmarshal([]byte(raw), &cm); err != nil {
			return false, fmt.Errorf("decode VMStack profile ConfigMap %s: %w", ref.Name, err)
		}
		key := ref.ValuesKey
		if key == "" {
			key = "values.yaml"
		}
		if err := yaml.Unmarshal([]byte(cm.Data[key]), &values); err != nil {
			return false, fmt.Errorf("decode VMStack flags in ConfigMap %s", ref.Name)
		}
	}
	if len(parent.Spec.Values) != 0 {
		if err := json.Unmarshal(parent.Spec.Values, &values); err != nil {
			return false, fmt.Errorf("decode VMStack flags in HelmRelease %s", parent.Metadata.Name)
		}
	}
	flags := values.Observability
	return flags.Enabled != nil && !*flags.Enabled || flags.VMStack.Enabled != nil && !*flags.VMStack.Enabled, nil
}

type vmAgent struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		ReplicaCount             *int                  `json:"replicaCount"`
		ShardCount               int                   `json:"shardCount"`
		ScrapeInterval           string                `json:"scrapeInterval"`
		SelectAllByDefault       bool                  `json:"selectAllByDefault"`
		IgnoreNamespaceSelectors bool                  `json:"ignoreNamespaceSelectors"`
		ServiceSelector          *metav1.LabelSelector `json:"serviceScrapeSelector"`
		ServiceNamespaceSelector *metav1.LabelSelector `json:"serviceScrapeNamespaceSelector"`
		PodSelector              *metav1.LabelSelector `json:"podScrapeSelector"`
		PodNamespaceSelector     *metav1.LabelSelector `json:"podScrapeNamespaceSelector"`
		NodeSelector             *metav1.LabelSelector `json:"nodeScrapeSelector"`
		NodeNamespaceSelector    *metav1.LabelSelector `json:"nodeScrapeNamespaceSelector"`
		ExtraArgs                map[string]string     `json:"extraArgs"`
		RemoteWrite              []struct {
			URL string `json:"url"`
		} `json:"remoteWrite"`
	} `json:"spec"`
}

func (s *Observability) vmStackAgent(ctx context.Context) (vmAgent, error) {
	var releases observationList[vmChartRelease]
	if err := s.kubectl.GetJSON(ctx, &releases, "get", "helmreleases", "-n", clusterCreationHelmNamespace, "-o", "json"); err != nil {
		return vmAgent{}, fmt.Errorf("list HelmReleases for VMStack: %w", err)
	}
	var stack, parent *vmChartRelease
	for _, release := range releases.Items {
		switch release.Spec.Chart.Spec.Chart {
		case vmStackChart:
			if stack != nil {
				return vmAgent{}, fmt.Errorf("identify VMStack HelmRelease: found both %s and %s", stack.Metadata.Name, release.Metadata.Name)
			}
			stack = &release
		case "helm-soperator-fluxcd":
			parent = &release
		}
	}
	if stack == nil {
		if parent != nil {
			disabled, err := s.vmStackDisabled(ctx, *parent)
			if err != nil {
				return vmAgent{}, err
			}
			if disabled {
				s.runtime.Logf("VMStack is disabled by the observability profile")
				return vmAgent{}, godog.ErrSkip
			}
		}
		return vmAgent{}, fmt.Errorf("find the %s HelmRelease in %s", vmStackChart, clusterCreationHelmNamespace)
	}

	namespace := stack.Spec.TargetNamespace
	if namespace == "" {
		namespace = stack.Metadata.Namespace
	}
	var agents observationList[vmAgent]
	if err := s.kubectl.GetJSON(ctx, &agents, "get", "vmagents.operator.victoriametrics.com", "-n", namespace, "-o", "json"); err != nil {
		return vmAgent{}, fmt.Errorf("list VMStack agents in %s: %w", namespace, err)
	}
	var matches []vmAgent
	for _, agent := range agents.Items {
		if agent.Metadata.Labels["app.kubernetes.io/instance"] == stack.Spec.ReleaseName ||
			agent.Metadata.Name == stack.Spec.ReleaseName+"-"+vmStackChart {
			matches = append(matches, agent)
		}
	}
	if len(matches) != 1 {
		return vmAgent{}, fmt.Errorf("expected one VMAgent for release %s in %s, found %d",
			stack.Spec.ReleaseName, namespace, len(matches))
	}
	agent := matches[0]
	if agent.Spec.ShardCount > 1 {
		s.runtime.Logf("VMAgent %s uses multiple scrape shards", agent.Metadata.Name)
		return vmAgent{}, godog.ErrSkip
	}
	return agent, nil
}

func (s *Observability) readyVMAgentPods(ctx context.Context, agent vmAgent) ([]corev1.Pod, error) {
	selector := "app.kubernetes.io/name=vmagent,app.kubernetes.io/instance=" + agent.Metadata.Name
	var pods corev1.PodList
	if err := s.kubectl.GetJSON(ctx, &pods, "get", "pods", "-n", agent.Metadata.Namespace, "-l", selector, "-o", "json"); err != nil {
		return nil, fmt.Errorf("list pods for VMAgent %s: %w", agent.Metadata.Name, err)
	}
	var ready []corev1.Pod
	for _, pod := range pods.Items {
		if observationPodReady(pod) {
			ready = append(ready, pod)
		}
	}
	want := 1
	if agent.Spec.ReplicaCount != nil {
		want = *agent.Spec.ReplicaCount
	}
	if want < 1 || len(ready) != want {
		return nil, fmt.Errorf("expected %d ready pod(s) for VMAgent %s, found %d", want, agent.Metadata.Name, len(ready))
	}
	return ready, nil
}

func observationPodReady(pod corev1.Pod) bool {
	return pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning && kubeobjects.PodReady(pod)
}

func (s *Observability) vmAgentGet(ctx context.Context, agent vmAgent, pod corev1.Pod, path string) (string, error) {
	port := int32(8429)
	for _, container := range pod.Spec.Containers {
		if container.Name == vmAgentName {
			for _, containerPort := range container.Ports {
				if containerPort.Name == "http" {
					port = containerPort.ContainerPort
				}
			}
		}
	}
	prefix := strings.TrimRight(agent.Spec.ExtraArgs["http.pathPrefix"], "/")
	name := fmt.Sprintf("%s:%d", pod.Name, port)
	if agent.Spec.ExtraArgs["tls"] == "true" {
		name = "https:" + name
	}
	endpoint := fmt.Sprintf("/api/v1/namespaces/%s/pods/%s/proxy%s%s", pod.Namespace, name, prefix, path)
	out, err := s.runtime.Kubectl().Run(ctx, "--request-timeout=20s", "get", "--raw", endpoint)
	if err != nil {
		return "", fmt.Errorf("read vmagent %s on pod %s/%s: %w", path, pod.Namespace, pod.Name, err)
	}
	return out, nil
}
