package sharedsteps

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/cucumber/godog"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	otelCollectorChart     = "opentelemetry-collector"
	otelLogPodSampleSize   = 3
	otelAcceptedLogRecords = "otelcol_receiver_accepted_log_records"
	otelSentLogRecords     = "otelcol_exporter_sent_log_records"
)

type otelLogCollectorFlags struct {
	Enabled *bool `json:"enabled" yaml:"enabled"`
}

func (s *Observability) requireOTelLogCollector(ctx context.Context, collector string) error {
	releases, err := s.listObservabilityHelmReleases(ctx)
	if err != nil {
		return err
	}
	name := otelCollectorChart + "-" + collector
	for _, release := range releases {
		if release.Spec.Chart.Spec.Chart == otelCollectorChart && release.Spec.ReleaseName == name {
			s.otelLogs = release
			return nil
		}
	}
	flags, known, err := s.observabilityProfile(ctx, releases)
	if err != nil {
		return err
	}
	otel := flags.Observability.OpenTelemetry
	jailLogsEnabled := otel.JailLogs.Enabled
	if jailLogsEnabled == nil {
		jailLogsEnabled = otel.Logs.Values.JailLogs.Enabled
	}
	if known && (explicitlyDisabled(flags.Observability.Enabled) || explicitlyDisabled(otel.Enabled) ||
		(collector == "jail-logs" && explicitlyDisabled(jailLogsEnabled))) {
		s.runtime.Logf("OpenTelemetry collector %s is disabled by the observability profile", name)
		return godog.ErrSkip
	}
	return fmt.Errorf("find OpenTelemetry HelmRelease for %s in %s", name, clusterCreationHelmNamespace)
}

type otelLogPod struct {
	address     string
	containerID string
	configMap   string
}

func otelLogPodSettings(pod corev1.Pod) (otelLogPod, error) {
	for _, c := range pod.Spec.Containers {
		for _, mount := range c.VolumeMounts {
			if mount.MountPath != "/conf" {
				continue
			}
			for _, volume := range pod.Spec.Volumes {
				if volume.Name != mount.Name || volume.ConfigMap == nil {
					continue
				}
				for _, status := range pod.Status.ContainerStatuses {
					if status.Name == c.Name && status.Ready && status.ContainerID != "" {
						port := int32(8888)
						for _, declared := range c.Ports {
							if declared.Name == "metrics" {
								port = declared.ContainerPort
								break
							}
						}
						return otelLogPod{
							address:     fmt.Sprintf("%s:%d", pod.Name, port),
							containerID: status.ContainerID,
							configMap:   volume.ConfigMap.Name,
						}, nil
					}
				}
			}
		}
	}
	return otelLogPod{}, fmt.Errorf("find a ready OpenTelemetry container with a config map mounted at /conf in %s/%s", pod.Namespace, pod.Name)
}

type otelLogRoutes struct {
	receivers map[string]struct{}
	exporters []string
}

func readOTelLogRoutes(config string) (otelLogRoutes, error) {
	var collector struct {
		Service struct {
			Pipelines map[string]struct {
				Receivers []string `yaml:"receivers"`
				Exporters []string `yaml:"exporters"`
			} `yaml:"pipelines"`
		} `yaml:"service"`
	}
	if err := yaml.Unmarshal([]byte(config), &collector); err != nil {
		return otelLogRoutes{}, errors.New("decode OpenTelemetry collector config")
	}
	receivers := make(map[string]struct{})
	exporters := make(map[string]struct{})
	for name, pipeline := range collector.Service.Pipelines {
		if name != "logs" && !strings.HasPrefix(name, "logs/") {
			continue
		}
		if len(pipeline.Exporters) == 0 {
			return otelLogRoutes{}, fmt.Errorf("OpenTelemetry pipeline %s has no exporters", name)
		}
		hasDestination := false
		for _, exporter := range pipeline.Exporters {
			kind, _, _ := strings.Cut(exporter, "/")
			// The upstream Helm chart has a default OTLP-to-console debug pipeline.
			if kind == "debug" {
				continue
			}
			hasDestination = true
			exporters[exporter] = struct{}{}
		}
		if hasDestination {
			for _, receiver := range pipeline.Receivers {
				receivers[receiver] = struct{}{}
			}
		}
	}
	if len(receivers) == 0 || len(exporters) == 0 {
		return otelLogRoutes{}, errors.New("OpenTelemetry collector has no log pipeline with a receiver and an export destination")
	}
	return otelLogRoutes{receivers: receivers, exporters: slices.Sorted(maps.Keys(exporters))}, nil
}

type otelLogCounters struct {
	accepted float64
	sent     map[string]float64
}

func parseOTelLogCounters(raw string, routes otelLogRoutes) (otelLogCounters, error) {
	counters := otelLogCounters{sent: make(map[string]float64)}
	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(raw))
	if err != nil {
		return counters, errors.New("decode OpenTelemetry Prometheus exposition")
	}
	for _, name := range []string{otelAcceptedLogRecords, otelSentLogRecords} {
		labelName := "receiver"
		if name == otelSentLogRecords {
			labelName = "exporter"
		}
		family := families[name]
		if family == nil {
			family = families[name+"_total"]
		}
		for _, metric := range family.GetMetric() {
			value := metric.GetCounter().GetValue() + metric.GetUntyped().GetValue()
			if (metric.GetCounter() == nil && metric.GetUntyped() == nil) || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
				return counters, fmt.Errorf("invalid log counter in %s", name)
			}
			var component string
			for _, label := range metric.GetLabel() {
				if label.GetName() == labelName {
					component = label.GetValue()
					break
				}
			}
			if component == "" {
				return counters, fmt.Errorf("OpenTelemetry counter %s is missing its %s label", name, labelName)
			}
			if name == otelAcceptedLogRecords {
				if _, selected := routes.receivers[component]; selected {
					counters.accepted += value
				}
				continue
			}
			counters.sent[component] += value
		}
	}
	return counters, nil
}

func (current otelLogCounters) progressSince(baseline otelLogCounters, exporters []string) (reset bool, err error) {
	if current.accepted < baseline.accepted {
		return true, nil
	}
	var waiting []string
	for _, exporter := range exporters {
		sent, present := current.sent[exporter]
		if present && sent < baseline.sent[exporter] {
			return true, nil
		}
		if sent <= baseline.sent[exporter] {
			waiting = append(waiting, exporter)
		}
	}
	if current.accepted == baseline.accepted {
		return false, fmt.Errorf("accepted log record counter did not increase (value %g)", current.accepted)
	}
	if len(waiting) > 0 {
		return false, fmt.Errorf("accepted %g new log records, but no successful sends by exporter(s) %s", current.accepted-baseline.accepted, strings.Join(waiting, ", "))
	}
	return false, nil
}

type otelLogBaseline struct {
	pod      otelLogPod
	routes   otelLogRoutes
	counters otelLogCounters
}

func (s *Observability) checkOTelLogFlow(ctx context.Context) error {
	release := s.otelLogs
	namespace := release.targetNamespace()
	selector := "app.kubernetes.io/instance=" + release.Spec.ReleaseName
	baselines := make(map[types.UID]otelLogBaseline)
	return s.runtime.WaitFor(ctx, "log collection and export by "+release.Spec.ReleaseName, vmStackWait, vmStackPoll, func(ctx context.Context) (bool, error) {
		var pods corev1.PodList
		if err := s.kubectl.GetJSON(ctx, &pods, "get", "pods", "-n", namespace, "-l", selector, "-o", "json"); err != nil {
			return false, fmt.Errorf("list OpenTelemetry pods in %s: %w", namespace, err)
		}
		current := make(map[types.UID]otelLogBaseline)
		var problems []error
		for _, pod := range pods.Items {
			if !observationPodReady(pod) {
				continue
			}
			baseline, err := s.observeOTelLogPod(ctx, pod, baselines[pod.UID])
			if err == nil {
				return true, nil
			}
			current[pod.UID] = baseline
			problems = append(problems, fmt.Errorf("OpenTelemetry pod %s/%s: %w", pod.Namespace, pod.Name, err))
			if len(current) == otelLogPodSampleSize {
				break
			}
		}
		baselines = current
		if len(problems) == 0 {
			return false, fmt.Errorf("no ready OpenTelemetry pods for %s in %s", release.Spec.ReleaseName, namespace)
		}
		return false, errors.Join(problems...)
	})
}

func (s *Observability) observeOTelLogPod(ctx context.Context, pod corev1.Pod, baseline otelLogBaseline) (otelLogBaseline, error) {
	settings, err := otelLogPodSettings(pod)
	if err != nil {
		return baseline, err
	}
	routes := baseline.routes
	if baseline.pod != settings {
		var config corev1.ConfigMap
		if err := s.kubectl.GetJSON(ctx, &config, "get", "configmap", settings.configMap, "-n", pod.Namespace, "-o", "json"); err != nil {
			return baseline, fmt.Errorf("read mounted collector configuration %s: %w", settings.configMap, err)
		}
		routes, err = readOTelLogRoutes(config.Data["relay"])
		if err != nil {
			return baseline, fmt.Errorf("read log pipelines in config map %s: %w", settings.configMap, err)
		}
	}
	raw, err := s.observabilityPodGet(ctx, pod.Namespace, settings.address, "/metrics")
	if err != nil {
		return baseline, fmt.Errorf("read collector metrics: %w", err)
	}
	counters, err := parseOTelLogCounters(raw, routes)
	if err != nil {
		return baseline, err
	}
	if baseline.pod != settings {
		return otelLogBaseline{pod: settings, routes: routes, counters: counters}, errors.New("waiting for log counters to increase from baseline")
	}
	reset, err := counters.progressSince(baseline.counters, routes.exporters)
	if reset {
		baseline.counters = counters
		return baseline, errors.New("log counters reset, waiting for new progress")
	}
	return baseline, err
}
