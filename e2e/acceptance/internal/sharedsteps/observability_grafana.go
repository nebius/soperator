package sharedsteps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const (
	monitoringDashboardsChart = "helm-soperator-monitoring-dashboards"
	clusterHealthDashboardUID = "soperator-cluster-health"
	soperatorVersionPanel     = "Soperator Version"
	grafanaDashboardPath      = "/apis/dashboard.grafana.app/v1/namespaces/default/dashboards/" + clusterHealthDashboardUID
	grafanaQueryPath          = "/api/ds/query"
)

type grafanaDeployment struct {
	stack      vmChartRelease
	dashboards vmChartRelease
	proxyPath  string
}

func (s *Observability) requireGrafanaDeployment(ctx context.Context) error {
	releases, err := s.listObservabilityHelmReleases(ctx)
	if err != nil {
		return err
	}
	stack, err := s.vmStackRelease(ctx, releases)
	if err != nil {
		return err
	}
	type componentFlag struct {
		Enabled *bool `json:"enabled" yaml:"enabled"`
	}
	var components struct {
		Grafana  componentFlag `json:"grafana"  yaml:"grafana"`
		VMSingle componentFlag `json:"vmsingle" yaml:"vmsingle"`
	}
	known, err := s.readObservabilityFlags(ctx, *stack, &components)
	if err != nil {
		return err
	}
	if known && (explicitlyDisabled(components.Grafana.Enabled) || explicitlyDisabled(components.VMSingle.Enabled)) {
		s.runtime.Logf("Grafana or local VMSingle is disabled by the VMStack profile")
		return godog.ErrSkip
	}

	dashboards, err := findObservabilityHelmRelease(releases, monitoringDashboardsChart)
	if err != nil {
		return err
	}
	if dashboards == nil {
		flags, known, err := s.observabilityProfile(ctx, releases)
		if err != nil {
			return err
		}
		if known && (explicitlyDisabled(flags.Soperator.Enabled) || explicitlyDisabled(flags.Soperator.MonitoringDashboards.Enabled)) {
			s.runtime.Logf("Soperator monitoring dashboards are disabled by the observability profile")
			return godog.ErrSkip
		}
		return fmt.Errorf("find the %s HelmRelease in %s", monitoringDashboardsChart, clusterCreationHelmNamespace)
	}
	if stack.Spec.ReleaseName == "" || dashboards.Spec.ReleaseName == "" {
		return fmt.Errorf("identify Grafana and dashboard resources: HelmReleases %s and %s must have release names", stack.Metadata.Name, dashboards.Metadata.Name)
	}
	s.grafana = grafanaDeployment{stack: *stack, dashboards: *dashboards}
	return nil
}

func (s *Observability) checkGrafanaReady(ctx context.Context) error {
	return s.runtime.WaitFor(ctx, "healthy Grafana API", vmStackWait, vmStackPoll, func(ctx context.Context) (bool, error) {
		namespace := s.grafana.stack.targetNamespace()
		selector := "app.kubernetes.io/name=grafana,app.kubernetes.io/instance=" + s.grafana.stack.Spec.ReleaseName
		var services corev1.ServiceList
		if err := s.kubectl.GetJSON(ctx, &services, "get", "services", "-n", namespace, "-l", selector, "-o", "json"); err != nil {
			return false, fmt.Errorf("list Grafana services in %s: %w", namespace, err)
		}
		if len(services.Items) != 1 || len(services.Items[0].Spec.Ports) == 0 {
			return false, fmt.Errorf("expected one Grafana Service with an HTTP port in %s, found %d services", namespace, len(services.Items))
		}
		service := services.Items[0]
		port := service.Spec.Ports[0].Port
		for _, candidate := range service.Spec.Ports {
			if candidate.Name == "http-web" {
				port = candidate.Port
				break
			}
		}
		s.grafana.proxyPath = fmt.Sprintf("/api/v1/namespaces/%s/services/%s:%d/proxy", namespace, service.Name, port)
		var health struct {
			Database string `json:"database"`
		}
		if err := s.getGrafanaJSON(ctx, "/api/health", &health); err != nil {
			return false, err
		}
		if health.Database != "ok" {
			return false, fmt.Errorf("Grafana health database is %q, expected ok", health.Database)
		}
		return true, nil
	})
}

func (s *Observability) getGrafanaJSON(ctx context.Context, path string, result any) error {
	raw, err := s.runtime.Kubectl().Run(ctx, "--request-timeout=20s", "get", "--raw", s.grafana.proxyPath+path)
	if err != nil {
		return fmt.Errorf("read Grafana %s: %w", path, err)
	}
	if err := json.Unmarshal([]byte(raw), result); err != nil {
		return fmt.Errorf("decode Grafana %s: %w", path, err)
	}
	return nil
}

func (s *Observability) checkGrafanaDashboards(ctx context.Context) error {
	return s.runtime.WaitFor(ctx, "published Soperator dashboards in Grafana", vmStackWait, vmStackPoll, func(ctx context.Context) (bool, error) {
		release := s.grafana.dashboards
		selector := "grafana_dashboard=1,app.kubernetes.io/instance=" + release.Spec.ReleaseName
		var maps corev1.ConfigMapList
		if err := s.kubectl.GetJSON(ctx, &maps, "get", "configmaps", "-n", release.targetNamespace(), "-l", selector, "-o", "json"); err != nil {
			return false, fmt.Errorf("list Soperator dashboard ConfigMaps: %w", err)
		}
		expected, err := publishedDashboardUIDs(maps.Items)
		if err != nil {
			return false, err
		}
		var loaded []struct {
			UID string `json:"uid"`
		}
		if err := s.getGrafanaJSON(ctx, "/api/search?type=dash-db&limit=5000", &loaded); err != nil {
			return false, err
		}
		for _, dashboard := range loaded {
			delete(expected, dashboard.UID)
		}
		if len(expected) != 0 {
			var missing []string
			for uid := range expected {
				missing = append(missing, uid)
			}
			slices.Sort(missing)
			return false, fmt.Errorf("Grafana has not loaded dashboard UIDs: %s", strings.Join(missing, ", "))
		}
		return true, nil
	})
}

func publishedDashboardUIDs(maps []corev1.ConfigMap) (map[string]struct{}, error) {
	uids := make(map[string]struct{})
	for _, cm := range maps {
		for key, data := range cm.Data {
			if !strings.HasSuffix(key, ".json") {
				continue
			}
			var dashboard struct {
				UID string `json:"uid"`
			}
			if err := json.Unmarshal([]byte(data), &dashboard); err != nil || dashboard.UID == "" {
				return nil, fmt.Errorf("read dashboard UID from ConfigMap %s/%s key %s", cm.Namespace, cm.Name, key)
			}
			if _, duplicate := uids[dashboard.UID]; duplicate {
				return nil, fmt.Errorf("dashboard UID %q is published more than once", dashboard.UID)
			}
			uids[dashboard.UID] = struct{}{}
		}
	}
	if _, ok := uids[clusterHealthDashboardUID]; !ok {
		return nil, fmt.Errorf("dashboard %s is missing from Soperator dashboard ConfigMaps", clusterHealthDashboardUID)
	}
	return uids, nil
}

type grafanaDatasource struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

func (s *Observability) dashboardDatasource(ctx context.Context, dashboard grafanaDashboard) (grafanaDatasource, error) {
	reference, err := dashboard.datasourceReference()
	if err != nil {
		return grafanaDatasource{}, err
	}
	var datasources []grafanaDatasource
	if err := s.getGrafanaJSON(ctx, "/api/datasources", &datasources); err != nil {
		return grafanaDatasource{}, err
	}
	index := slices.IndexFunc(datasources, func(ds grafanaDatasource) bool { return ds.UID == reference })
	if index < 0 {
		index = slices.IndexFunc(datasources, func(ds grafanaDatasource) bool { return ds.Name == reference })
	}
	if index < 0 {
		return grafanaDatasource{}, fmt.Errorf("dashboard %s selects datasource %q which is not provisioned", clusterHealthDashboardUID, reference)
	}
	ds := datasources[index]
	if ds.Type != "prometheus" || ds.UID == "" {
		return grafanaDatasource{}, fmt.Errorf("dashboard %s selects datasource %q, expected a Prometheus datasource with a UID", clusterHealthDashboardUID, reference)
	}
	return ds, nil
}

func (s *Observability) requireLocalVMSingleDatasource(ctx context.Context, ds grafanaDatasource) error {
	endpoint, err := url.Parse(ds.URL)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		return fmt.Errorf("Grafana datasource %q has an invalid HTTP endpoint", ds.UID)
	}
	services, err := s.localVMSingleServices(ctx, s.grafana.stack)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(services, func(service corev1.Service) bool { return isVMSingleServiceURL(service, endpoint) }) {
		return fmt.Errorf("Grafana datasource %q does not point to the local VMSingle in %s (%d services found)", ds.UID, s.grafana.stack.targetNamespace(), len(services))
	}
	return nil
}

func (s *Observability) localVMSingleServices(ctx context.Context, stack vmChartRelease) ([]corev1.Service, error) {
	namespace := stack.targetNamespace()
	var vmsingles observationList[struct {
		Metadata metav1.ObjectMeta `json:"metadata"`
	}]
	if err := s.kubectl.GetJSON(ctx, &vmsingles, "get", "vmsingles.operator.victoriametrics.com", "-n", namespace, "-o", "json"); err != nil {
		return nil, fmt.Errorf("list VMSingle resources in %s: %w", namespace, err)
	}
	var names []string
	for _, vm := range vmsingles.Items {
		if vm.Metadata.Labels["app.kubernetes.io/instance"] == stack.Spec.ReleaseName ||
			vm.Metadata.Name == stack.Spec.ReleaseName+"-"+vmStackChart {
			names = append(names, vm.Metadata.Name)
		}
	}
	if len(names) != 1 {
		return nil, fmt.Errorf("expected one VMSingle for VMStack release %s in %s, found %d", stack.Spec.ReleaseName, namespace, len(names))
	}
	var services corev1.ServiceList
	selector := "app.kubernetes.io/name=vmsingle,app.kubernetes.io/instance=" + names[0]
	if err := s.kubectl.GetJSON(ctx, &services, "get", "services", "-n", namespace, "-l", selector, "-o", "json"); err != nil {
		return nil, fmt.Errorf("list services for VMSingle %s/%s: %w", namespace, names[0], err)
	}
	return services.Items, nil
}

func isVMSingleServiceURL(service corev1.Service, endpoint *url.URL) bool {
	qualified := service.Name + "." + service.Namespace
	host := strings.TrimSuffix(endpoint.Hostname(), ".")
	if service.Spec.Type == corev1.ServiceTypeExternalName ||
		(host != service.Name && host != qualified && host != qualified+".svc" && host != qualified+".svc.cluster.local") {
		return false
	}
	port := endpoint.Port()
	if port == "" {
		port = "80"
		if endpoint.Scheme == "https" {
			port = "443"
		}
	}
	return slices.ContainsFunc(service.Spec.Ports, func(candidate corev1.ServicePort) bool {
		return port == strconv.Itoa(int(candidate.Port))
	})
}

type grafanaPanelQuery struct {
	RefID      string `json:"refId"`
	Expr       string `json:"expr"`
	Datasource struct {
		UID  string `json:"uid"`
		Type string `json:"type"`
	} `json:"datasource"`
	Instant    bool   `json:"instant"`
	Format     string `json:"format"`
	IntervalMs int    `json:"intervalMs"`
	Hide       bool   `json:"hide,omitempty"`
}

type grafanaDashboard struct {
	Spec struct {
		Panels []struct {
			Title   string              `json:"title"`
			Targets []grafanaPanelQuery `json:"targets"`
		} `json:"panels"`
		Templating struct {
			List []struct {
				Name       string          `json:"name"`
				Type       string          `json:"type"`
				Query      json.RawMessage `json:"query"`
				IncludeAll bool            `json:"includeAll"`
				AllValue   string          `json:"allValue"`
				Current    struct {
					Value json.RawMessage `json:"value"`
				} `json:"current"`
			} `json:"list"`
		} `json:"templating"`
	} `json:"spec"`
}

func (dashboard grafanaDashboard) datasourceReference() (string, error) {
	for _, variable := range dashboard.Spec.Templating.List {
		if variable.Name != "datasource" {
			continue
		}
		var plugin string
		if variable.Type != "datasource" || json.Unmarshal(variable.Query, &plugin) != nil || plugin != "prometheus" {
			return "", fmt.Errorf("dashboard %s datasource variable must select Prometheus datasources", clusterHealthDashboardUID)
		}
		var reference string
		if err := json.Unmarshal(variable.Current.Value, &reference); err != nil || reference == "" {
			return "", fmt.Errorf("dashboard %s has no saved datasource selection", clusterHealthDashboardUID)
		}
		return reference, nil
	}
	return "", fmt.Errorf("dashboard %s has no datasource variable", clusterHealthDashboardUID)
}

func (dashboard grafanaDashboard) versionQuery(ds grafanaDatasource) (grafanaPanelQuery, error) {
	var allClusters string
	for _, variable := range dashboard.Spec.Templating.List {
		if variable.Name == "cluster" && variable.IncludeAll {
			allClusters = variable.AllValue
		}
	}
	if allClusters == "" {
		return grafanaPanelQuery{}, fmt.Errorf("dashboard %s has no All value for the cluster variable", clusterHealthDashboardUID)
	}
	var targets []grafanaPanelQuery
	for _, panel := range dashboard.Spec.Panels {
		if panel.Title != soperatorVersionPanel {
			continue
		}
		for _, target := range panel.Targets {
			if !target.Hide {
				targets = append(targets, target)
			}
		}
	}
	if len(targets) != 1 || !targets[0].Instant || targets[0].RefID == "" || strings.TrimSpace(targets[0].Expr) == "" ||
		targets[0].Datasource.Type != "prometheus" || targets[0].Datasource.UID != "${datasource}" {
		return grafanaPanelQuery{}, fmt.Errorf("expected one visible Prometheus instant query using the datasource variable in panel %q", soperatorVersionPanel)
	}
	query := targets[0]
	query.Expr = strings.NewReplacer("${cluster:regex}", allClusters, "${cluster}", allClusters, "$cluster", allClusters).Replace(query.Expr)
	if strings.Contains(query.Expr, "$") {
		return grafanaPanelQuery{}, fmt.Errorf("panel %q has unresolved query variables", soperatorVersionPanel)
	}
	query.Datasource.UID = ds.UID
	query.Format = "time_series"
	query.IntervalMs = 30_000
	return query, nil
}

type grafanaQueryResponse struct {
	Message string `json:"message"`
	Results map[string]struct {
		Status int    `json:"status"`
		Error  string `json:"error"`
		Frames []struct {
			Schema struct {
				Fields []struct {
					Type   string            `json:"type"`
					Labels map[string]string `json:"labels"`
				} `json:"fields"`
			} `json:"schema"`
			Data struct {
				Values [][]json.RawMessage `json:"values"`
			} `json:"data"`
		} `json:"frames"`
	} `json:"results"`
}

func (response grafanaQueryResponse) requireVersion(refID, version string) error {
	result, ok := response.Results[refID]
	if !ok || result.Status >= http.StatusBadRequest || result.Error != "" {
		return fmt.Errorf("Grafana query %s did not succeed (status=%d): %s", refID, result.Status, result.Error)
	}
	for _, frame := range result.Frames {
		for i, field := range frame.Schema.Fields {
			if field.Type != "number" || field.Labels["cr_version"] != version || i >= len(frame.Data.Values) {
				continue
			}
			for _, raw := range frame.Data.Values[i] {
				var sample *float64
				if err := json.Unmarshal(raw, &sample); err == nil && sample != nil {
					return nil
				}
			}
		}
	}
	return fmt.Errorf("Grafana query %s returned no numeric sample with cr_version=%q", refID, version)
}

func (s *Observability) checkGrafanaPanel(ctx context.Context) error {
	var cluster struct {
		Spec struct {
			CRVersion string `json:"crVersion"`
		} `json:"spec"`
	}
	if err := s.kubectl.GetJSON(ctx, &cluster, "get", "slurmcluster", s.clusterName, "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
		return fmt.Errorf("read SlurmCluster %s for the Grafana version panel: %w", s.clusterName, err)
	}
	if cluster.Spec.CRVersion == "" {
		return fmt.Errorf("SlurmCluster %s has no spec.crVersion", s.clusterName)
	}
	var query grafanaPanelQuery
	if err := s.runtime.WaitFor(ctx, "Grafana version panel and local VMSingle datasource", vmStackWait, vmStackPoll, func(ctx context.Context) (bool, error) {
		var dashboard grafanaDashboard
		if err := s.getGrafanaJSON(ctx, grafanaDashboardPath, &dashboard); err != nil {
			return false, err
		}
		ds, err := s.dashboardDatasource(ctx, dashboard)
		if err != nil {
			return false, err
		}
		if err := s.requireLocalVMSingleDatasource(ctx, ds); err != nil {
			return false, err
		}
		query, err = dashboard.versionQuery(ds)
		return err == nil, err
	}); err != nil {
		return err
	}
	return s.queryGrafana(ctx, query, cluster.Spec.CRVersion)
}

func (s *Observability) queryGrafana(ctx context.Context, query grafanaPanelQuery, version string) error {
	body, err := json.Marshal(struct {
		From    string              `json:"from"`
		To      string              `json:"to"`
		Queries []grafanaPanelQuery `json:"queries"`
	}{From: "now-5m", To: "now", Queries: []grafanaPanelQuery{query}})
	if err != nil {
		return fmt.Errorf("encode Grafana panel query: %w", err)
	}
	dir, err := os.MkdirTemp("", "sop-gf-")
	if err != nil {
		return fmt.Errorf("create temporary directory for Grafana query proxy: %w", err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "api.sock")
	// kubectl get --raw handles GET, but Grafana's query endpoint requires a JSON POST.
	proxyCtx, stopProxy := context.WithCancel(ctx)
	proxyDone := make(chan struct{})
	var proxyErr error
	go func() {
		defer close(proxyDone)
		_, proxyErr = s.runtime.Kubectl().Run(proxyCtx, "proxy", "--unix-socket="+socket)
	}()
	defer func() {
		stopProxy()
		<-proxyDone
	}()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return s.runtime.WaitFor(ctx, "Soperator version metric through Grafana", vmStackWait, vmStackPoll, func(ctx context.Context) (bool, error) {
		select {
		case <-proxyDone:
			return false, &framework.PermanentError{Err: fmt.Errorf("kubectl proxy exited before the Grafana query completed: %v", proxyErr)}
		default:
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost"+s.grafana.proxyPath+grafanaQueryPath, bytes.NewReader(body))
		if err != nil {
			return false, &framework.PermanentError{Err: err}
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return false, fmt.Errorf("query Grafana via Kubernetes service proxy: %w", err)
		}
		defer res.Body.Close()
		var response grafanaQueryResponse
		if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
			return false, fmt.Errorf("decode Grafana query response (HTTP %d): %w", res.StatusCode, err)
		}
		if res.StatusCode != http.StatusOK {
			detail := response.Results[query.RefID].Error
			if detail == "" {
				detail = response.Message
			}
			if detail != "" {
				return false, fmt.Errorf("Grafana query failed (HTTP %d): %s", res.StatusCode, detail)
			}
			return false, fmt.Errorf("Grafana query failed (HTTP %d)", res.StatusCode)
		}
		err = response.requireVersion(query.RefID, version)
		return err == nil, err
	})
}
