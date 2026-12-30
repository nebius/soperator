package sharedsteps

import (
	"context"
	"fmt"
	"strings"

	"github.com/cucumber/godog"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const observabilityNamespace = "monitoring-system"

type Observability struct {
	selector    *framework.WorkerSelector
	kubectl     *framework.KubectlClient
	runtime     framework.Runtime
	clusterName string

	ib           infinibandCheck
	agent        vmAgent
	pools        scrapePools
	destinations []string
	grafana      grafanaDeployment
	otelLogs     vmChartRelease
}

func NewObservability(kubectl *framework.KubectlClient, runtime framework.Runtime, clusterName string, selector *framework.WorkerSelector) *Observability {
	return &Observability{kubectl: kubectl, runtime: runtime, clusterName: clusterName, selector: selector}
}

func (s *Observability) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^the kube-state-metrics VMServiceScrape carries the soperator scrape endpoints$`, s.checkKubeStateMetricsScrape)
	sc.Given(`^VMStack is enabled$`, s.requireVMStackEnabled)
	sc.Given(`^InfiniBand monitoring through the logs agent is enabled$`, s.requireInfinibandAgent)
	sc.Given(`^a healthy GPU worker has active InfiniBand ports$`, s.requireInfinibandWorker)
	sc.Then(`^VMSingle receives fresh traffic and error counters for each active port$`, s.checkInfinibandCounters)
	sc.Then(`^the counters match the worker's node_exporter labels without duplicate series$`, s.checkInfinibandLabels)
	sc.Given(`^at least one remote write destination is configured$`, s.requireRemoteWriteDestinations)
	sc.Then(`^every selected Prometheus monitor has a corresponding VictoriaMetrics scrape configuration$`, s.checkVMStackScrapeMonitors)
	sc.Then(`^each VMAgent replica reports exactly the expected targets with fresh successful scrapes and samples where expected$`, s.checkVMStackScraping)
	sc.Then(`^each VMAgent replica successfully sends new metrics to every configured destination$`, s.checkVMStackRemoteWrite)
	sc.Given(`^VMStack provides Grafana and a local VMSingle with Soperator dashboards$`, s.requireGrafanaDeployment)
	sc.Then(`^Grafana is ready$`, s.checkGrafanaReady)
	sc.Then(`^Grafana has loaded the published Soperator dashboards$`, s.checkGrafanaDashboards)
	sc.Then(`^the Soperator Version panel returns the cluster version from VMSingle$`, s.checkGrafanaPanel)
	sc.Given(`^the "(logs|jail-logs|events)" OpenTelemetry collector is enabled$`, s.requireOTelLogCollector)
	sc.Then(`^the collector accepts new log records and successfully exports to every configured log destination$`, s.checkOTelLogFlow)
	sc.Then(`^a new Slurm job's jail log reaches VictoriaLogs and every configured exporter sends logs$`, s.checkOTelJailLogFlow)
}

func (s *Observability) requireVMStackEnabled(ctx context.Context) error {
	agent, err := s.vmStackAgent(ctx)
	if err != nil {
		return err
	}
	s.agent = agent
	return nil
}

func (s *Observability) CleanupAndReset(context.Context) {
	s.ib = infinibandCheck{}
	s.agent = vmAgent{}
	s.pools = nil
	s.destinations = nil
	s.grafana = grafanaDeployment{}
	s.otelLogs = vmChartRelease{}
}

// The soperator-fluxcd chart passes the kube-state-metrics scrape config to the
// victoria-metrics-k8s-stack chart under the `vmScrape` values key. Keys the
// upstream chart does not read are silently dropped, and the generated
// VMServiceScrape falls back to the chart's built-in default - a single http
// endpoint (see SCHED-2105, where exactly that hid the maxScrapeSize override).
// The soperator-defined config has two endpoints, so their presence proves the
// values reached the rendered object.
func (s *Observability) checkKubeStateMetricsScrape(ctx context.Context) error {
	var scrapes vmServiceScrapeList
	if err := s.kubectl.GetJSON(ctx, &scrapes, "get", "vmservicescrapes", "-n", observabilityNamespace, "-o", "json"); err != nil {
		return fmt.Errorf("list VMServiceScrapes: %w", err)
	}
	if len(scrapes.Items) == 0 {
		return fmt.Errorf("no VMServiceScrapes found in namespace %s - is observability enabled on this cluster?", observabilityNamespace)
	}

	var ksm []vmServiceScrape
	for _, scrape := range scrapes.Items {
		if strings.Contains(scrape.Metadata.Name, "kube-state-metrics") {
			ksm = append(ksm, scrape)
		}
	}
	if len(ksm) != 1 {
		names := make([]string, 0, len(ksm))
		for _, scrape := range ksm {
			names = append(names, scrape.Metadata.Name)
		}
		return fmt.Errorf("expected exactly one kube-state-metrics VMServiceScrape in %s, got %d [%s]",
			observabilityNamespace, len(ksm), strings.Join(names, ", "))
	}

	endpoints := ksm[0].Spec.Endpoints
	if len(endpoints) != 2 {
		return fmt.Errorf("%s has %d endpoints, expected 2 (http + metrics): the soperator scrape config is being ignored by the vm-stack chart",
			ksm[0].Metadata.Name, len(endpoints))
	}
	var problems []string
	if endpoints[0].Port != "http" {
		problems = append(problems, fmt.Sprintf("endpoints[0].port=%q, expected \"http\"", endpoints[0].Port))
	}
	if endpoints[1].Port != "metrics" {
		problems = append(problems, fmt.Sprintf("endpoints[1].port=%q, expected \"metrics\"", endpoints[1].Port))
	}
	for i, endpoint := range endpoints {
		if !hasLabeldrop(endpoint) {
			problems = append(problems, fmt.Sprintf("endpoints[%d] lost the labeldrop relabel config", i))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s: %s", ksm[0].Metadata.Name, strings.Join(problems, "; "))
	}
	return nil
}

func hasLabeldrop(endpoint vmScrapeEndpoint) bool {
	for _, relabel := range endpoint.MetricRelabelConfigs {
		if relabel.Action == "labeldrop" {
			return true
		}
	}
	return false
}

type vmServiceScrapeList struct {
	Items []vmServiceScrape `json:"items"`
}

type vmServiceScrape struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Endpoints []vmScrapeEndpoint `json:"endpoints"`
	} `json:"spec"`
}

type vmScrapeEndpoint struct {
	Port                 string `json:"port"`
	MaxScrapeSize        string `json:"max_scrape_size"`
	MetricRelabelConfigs []struct {
		Action string `json:"action"`
	} `json:"metricRelabelConfigs"`
}
