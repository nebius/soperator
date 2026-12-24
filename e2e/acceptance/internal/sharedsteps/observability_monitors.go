package sharedsteps

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/labels"
)

func (s *Observability) requireScrapeMonitors(ctx context.Context, agent vmAgent, monitors []scrapeResource, namespaces map[string]labels.Set) error {
	// Prometheus CRDs are optional. If they are installed, compare the
	// published monitor definitions with the operator's converted resources.
	apiResources, err := s.runtime.Kubectl().Run(ctx, "api-resources", "--api-group=monitoring.coreos.com", "-o", "name")
	if err != nil {
		return fmt.Errorf("discover Prometheus monitor resources: %w", err)
	}
	names := strings.Fields(apiResources)
	var kinds []string
	for _, kind := range []string{"servicemonitors.monitoring.coreos.com", "podmonitors.monitoring.coreos.com"} {
		if slices.Contains(names, kind) {
			kinds = append(kinds, kind)
		}
	}
	var originals observationList[scrapeResource]
	if len(kinds) != 0 {
		if err := s.kubectl.GetJSON(ctx, &originals, "get", strings.Join(kinds, ","), "-A", "-o", "json"); err != nil {
			return fmt.Errorf("list published Prometheus monitors: %w", err)
		}
	}
	return validateScrapeMonitors(agent, monitors, originals.Items, namespaces)
}

func validateScrapeMonitors(agent vmAgent, monitors, originals []scrapeResource, namespaces map[string]labels.Set) error {
	type monitorKey struct {
		kind, namespace, name string
	}
	present := make(map[monitorKey]scrapeResource, len(monitors))
	var hasKubeStateMetrics bool
	for _, monitor := range monitors {
		if monitor.Metadata.DeletionTimestamp != nil {
			continue
		}
		present[monitorKey{monitor.Kind, monitor.Metadata.Namespace, monitor.Metadata.Name}] = monitor
		if monitor.Kind == vmServiceScrapeKind && monitor.Metadata.Namespace == agent.Metadata.Namespace &&
			strings.Contains(monitor.Metadata.Name, "kube-state-metrics") {
			selected, err := agent.selectsScrape(monitor, namespaces)
			if err != nil {
				return err
			}
			hasKubeStateMetrics = hasKubeStateMetrics || selected
		}
	}
	if !hasKubeStateMetrics {
		return fmt.Errorf("VMAgent has no kube-state-metrics VMServiceScrape in %s", agent.Metadata.Namespace)
	}

	var missing []string
	for _, original := range originals {
		if original.Metadata.DeletionTimestamp != nil {
			continue
		}
		if original.Kind == "ServiceMonitor" {
			original.Kind = vmServiceScrapeKind
		} else {
			original.Kind = vmPodScrapeKind
		}
		key := monitorKey{original.Kind, original.Metadata.Namespace, original.Metadata.Name}
		if _, ok := present[key]; ok {
			continue
		}
		selected, err := agent.selectsScrape(original, namespaces)
		if err != nil {
			return err
		}
		if selected {
			missing = append(missing, fmt.Sprintf("%s %s/%s", key.kind, key.namespace, key.name))
		}
	}
	if len(missing) != 0 {
		slices.Sort(missing)
		return fmt.Errorf("missing %d converted VictoriaMetrics scrapes: %s", len(missing), strings.Join(missing[:min(len(missing), 12)], ", "))
	}
	return nil
}
