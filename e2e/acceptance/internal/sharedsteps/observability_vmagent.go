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
		Enabled         *bool `json:"enabled" yaml:"enabled"`
		InfinibandAgent struct {
			Enabled bool `json:"enabled" yaml:"enabled"`
		} `json:"infinibandAgent"       yaml:"infinibandAgent"`
		PublicEndpointEnabled bool `json:"publicEndpointEnabled" yaml:"publicEndpointEnabled"`
		VMStack               struct {
			Enabled *bool `json:"enabled" yaml:"enabled"`
		} `json:"vmStack" yaml:"vmStack"`
		OpenTelemetry struct {
			Enabled  *bool                 `json:"enabled"  yaml:"enabled"`
			JailLogs otelLogCollectorFlags `json:"jailLogs" yaml:"jailLogs"`
			Logs     struct {
				Values struct {
					JailLogs otelLogCollectorFlags `json:"jailLogs" yaml:"jailLogs"`
				} `json:"values" yaml:"values"`
			} `json:"logs" yaml:"logs"`
		} `json:"opentelemetry" yaml:"opentelemetry"`
	} `json:"observability" yaml:"observability"`
	Soperator struct {
		Enabled              *bool `json:"enabled" yaml:"enabled"`
		MonitoringDashboards struct {
			Enabled *bool `json:"enabled" yaml:"enabled"`
		} `json:"monitoringDashboards" yaml:"monitoringDashboards"`
	} `json:"soperator" yaml:"soperator"`
}

func (s *Observability) readObservabilityFlags(ctx context.Context, release vmChartRelease, values any) (bool, error) {
	for _, ref := range release.Spec.ValuesFrom {
		// Only skip when the effective flags can be determined from readable values.
		if ref.Kind != "ConfigMap" || ref.TargetPath != "" {
			return false, nil
		}
		args := []string{"get", "configmap", ref.Name, "-n", release.Metadata.Namespace, "-o", "json"}
		if ref.Optional {
			args = append(args, "--ignore-not-found")
		}
		raw, err := s.runtime.Kubectl().Run(ctx, args...)
		if err != nil {
			return false, fmt.Errorf("read observability values ConfigMap %s: %w", ref.Name, err)
		}
		if strings.TrimSpace(raw) == "" && ref.Optional {
			continue
		}
		var cm corev1.ConfigMap
		if err := json.Unmarshal([]byte(raw), &cm); err != nil {
			return false, fmt.Errorf("decode observability values ConfigMap %s: %w", ref.Name, err)
		}
		key := ref.ValuesKey
		if key == "" {
			key = "values.yaml"
		}
		if err := yaml.Unmarshal([]byte(cm.Data[key]), values); err != nil {
			return false, fmt.Errorf("decode observability flags in ConfigMap %s", ref.Name)
		}
	}
	if len(release.Spec.Values) != 0 {
		if err := json.Unmarshal(release.Spec.Values, values); err != nil {
			return false, fmt.Errorf("decode observability flags in HelmRelease %s", release.Metadata.Name)
		}
	}
	return true, nil
}

func explicitlyDisabled(enabled *bool) bool {
	return enabled != nil && !*enabled
}

func (r vmChartRelease) targetNamespace() string {
	if r.Spec.TargetNamespace != "" {
		return r.Spec.TargetNamespace
	}
	return r.Metadata.Namespace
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

func (s *Observability) listObservabilityHelmReleases(ctx context.Context) ([]vmChartRelease, error) {
	var releases observationList[vmChartRelease]
	if err := s.kubectl.GetJSON(ctx, &releases, "get", "helmreleases", "-n", clusterCreationHelmNamespace, "-o", "json"); err != nil {
		return nil, fmt.Errorf("list HelmReleases for observability: %w", err)
	}
	return releases.Items, nil
}

func findObservabilityHelmRelease(releases []vmChartRelease, chart string) (*vmChartRelease, error) {
	var match *vmChartRelease
	for _, release := range releases {
		if release.Spec.Chart.Spec.Chart != chart {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("identify %s HelmRelease: found both %s and %s", chart, match.Metadata.Name, release.Metadata.Name)
		}
		match = &release
	}
	return match, nil
}

func (s *Observability) observabilityProfile(ctx context.Context, releases []vmChartRelease) (vmStackFlags, bool, error) {
	var flags vmStackFlags
	parent, err := findObservabilityHelmRelease(releases, "helm-soperator-fluxcd")
	if err != nil || parent == nil {
		return flags, false, err
	}
	known, err := s.readObservabilityFlags(ctx, *parent, &flags)
	return flags, known, err
}

func (s *Observability) vmStackRelease(ctx context.Context, releases []vmChartRelease) (*vmChartRelease, error) {
	stack, err := findObservabilityHelmRelease(releases, vmStackChart)
	if err != nil || stack != nil {
		return stack, err
	}
	flags, known, err := s.observabilityProfile(ctx, releases)
	if err != nil {
		return nil, err
	}
	if known && (explicitlyDisabled(flags.Observability.Enabled) || explicitlyDisabled(flags.Observability.VMStack.Enabled)) {
		s.runtime.Logf("VMStack is disabled by the observability profile")
		return nil, godog.ErrSkip
	}
	return nil, fmt.Errorf("find the %s HelmRelease in %s", vmStackChart, clusterCreationHelmNamespace)
}

func (s *Observability) vmStackAgent(ctx context.Context) (vmAgent, error) {
	releases, err := s.listObservabilityHelmReleases(ctx)
	if err != nil {
		return vmAgent{}, err
	}
	stack, err := s.vmStackRelease(ctx, releases)
	if err != nil {
		return vmAgent{}, err
	}
	namespace := stack.targetNamespace()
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
	out, err := s.observabilityPodGet(ctx, pod.Namespace, name, prefix+path)
	if err != nil {
		return "", fmt.Errorf("read vmagent %s on pod %s/%s: %w", path, pod.Namespace, pod.Name, err)
	}
	return out, nil
}

func (s *Observability) observabilityPodGet(ctx context.Context, namespace, podAddress, path string) (string, error) {
	endpoint := fmt.Sprintf("/api/v1/namespaces/%s/pods/%s/proxy%s", namespace, podAddress, path)
	return s.runtime.Kubectl().Run(ctx, "--request-timeout=20s", "get", "--raw", endpoint)
}
