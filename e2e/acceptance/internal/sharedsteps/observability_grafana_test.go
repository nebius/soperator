package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func TestGrafanaObservability(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fixture     grafanaFixture
		wantError   string
		wantQueries int
	}{
		{name: "loads dashboards and resolves datasource by name", wantQueries: 1},
		{name: "resolves datasource by UID", fixture: grafanaFixture{selectedDatasource: "local-vm"}, wantQueries: 1},
		{name: "Grafana database unavailable", fixture: grafanaFixture{unhealthy: true}, wantError: "Grafana health database is"},
		{name: "missing published dashboard", fixture: grafanaFixture{missingDashboard: true}, wantError: "has not loaded dashboard UIDs: other-dashboard"},
		{name: "missing datasource variable with local VMSingle available", fixture: grafanaFixture{missingDatasourceVariable: true}, wantError: "has no datasource variable"},
		{name: "selects a remote datasource with local VMSingle available", fixture: grafanaFixture{selectedDatasource: "remote-vm"}, wantError: `Grafana datasource "remote-vm" does not point to the local VMSingle`},
		{name: "selects an unknown datasource with local VMSingle available", fixture: grafanaFixture{selectedDatasource: "unknown-vm"}, wantError: `selects datasource "unknown-vm" which is not provisioned`},
		{name: "no samples", fixture: grafanaFixture{queryResponse: `{"results":{"A":{"status":200,"frames":[]}}}`}, wantError: "returned no numeric sample", wantQueries: 1},
		{name: "query error in HTTP 200", fixture: grafanaFixture{queryResponse: `{"results":{"A":{"status":200,"error":"query failed"}}}`}, wantError: "query failed", wantQueries: 1},
		{name: "sample belongs to a different version", fixture: grafanaFixture{queryResponse: strings.ReplaceAll(grafanaVersionResult, "6.0.0", "5.0.0")}, wantError: "returned no numeric sample", wantQueries: 1},
		{name: "version series has only a null sample", fixture: grafanaFixture{queryResponse: strings.ReplaceAll(grafanaVersionResult, "[1]", "[null]")}, wantError: "returned no numeric sample", wantQueries: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			runtime := &tc.fixture
			runtime.t = t
			steps := NewObservability(framework.NewKubectlClient(runtime), runtime, "slurm", nil)
			require.NoError(t, steps.requireGrafanaDeployment(ctx))
			err := steps.checkGrafanaReady(ctx)
			if err == nil {
				err = steps.checkGrafanaDashboards(ctx)
			}
			if err == nil {
				err = steps.checkGrafanaPanel(ctx)
			}
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
			assert.Equal(t, int32(tc.wantQueries), atomic.LoadInt32(&runtime.queries))
		})
	}
}

func TestGrafanaSkipsOnlyExplicitlyDisabledComponents(t *testing.T) {
	for _, tc := range []struct {
		values string
		skip   bool
	}{
		{values: `{"grafana":{"enabled":false}}`, skip: true},
		{values: `{"vmsingle":{"enabled":false}}`, skip: true},
		{values: `{"grafana":{"enabled":true}}`},
		{values: `{}`},
	} {
		t.Run(tc.values, func(t *testing.T) {
			runtime := &grafanaFixture{t: t, stackValues: tc.values}
			steps := NewObservability(framework.NewKubectlClient(runtime), runtime, "slurm", nil)
			err := steps.requireGrafanaDeployment(context.Background())
			if tc.skip {
				require.ErrorIs(t, err, godog.ErrSkip)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

const grafanaTestProxy = "/api/v1/namespaces/metrics/services/metrics-grafana:80/proxy"
const grafanaVersionResult = `{"results":{"A":{"status":200,"frames":[{"schema":{"fields":[{"type":"time"},{"type":"number","labels":{"cr_version":"6.0.0"}}]},"data":{"values":[[1780000000000],[1]]}}]}}}`

type grafanaFixture struct {
	framework.Runtime
	t                         *testing.T
	stackValues               string
	queryResponse             string
	selectedDatasource        string
	queries                   int32
	unhealthy                 bool
	missingDashboard          bool
	missingDatasourceVariable bool
}

func (r *grafanaFixture) Logf(string, ...any) {}

func (r *grafanaFixture) WaitFor(ctx context.Context, _ string, _, _ time.Duration, condition func(context.Context) (bool, error)) error {
	for {
		ok, err := condition(ctx)
		var dialErr *net.OpError
		if ok || !errors.As(err, &dialErr) || dialErr.Op != "dial" || dialErr.Net != "unix" {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (r *grafanaFixture) Kubectl() framework.ArgsScope {
	return framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
		cmd := strings.Join(args, " ")
		switch cmd {
		case "get helmreleases -n flux-system -o json":
			values := r.stackValues
			if values == "" {
				values = "{}"
			}
			return fmt.Sprintf(`{"items":[{"metadata":{"name":"vm-stack","namespace":"flux-system"},"spec":{"chart":{"spec":{"chart":"victoria-metrics-k8s-stack"}},"releaseName":"metrics","targetNamespace":"metrics","values":%s}},{"metadata":{"name":"dashboard-release","namespace":"flux-system"},"spec":{"chart":{"spec":{"chart":"helm-soperator-monitoring-dashboards"}},"releaseName":"dashboards","targetNamespace":"dashboard-space"}}]}`, values), nil
		case "get services -n metrics -l app.kubernetes.io/name=grafana,app.kubernetes.io/instance=metrics -o json":
			return `{"items":[{"metadata":{"name":"metrics-grafana","namespace":"metrics"},"spec":{"ports":[{"name":"http-web","port":80}]}}]}`, nil
		case "get configmaps -n dashboard-space -l grafana_dashboard=1,app.kubernetes.io/instance=dashboards -o json":
			return `{"items":[{"data":{"cluster.json":"{\"uid\":\"soperator-cluster-health\"}","other.json":"{\"uid\":\"other-dashboard\"}"}}]}`, nil
		case "get slurmcluster slurm -n soperator -o json":
			return `{"spec":{"crVersion":"6.0.0"}}`, nil
		case "get vmsingles.operator.victoriametrics.com -n metrics -o json":
			return `{"items":[{"metadata":{"name":"vm-local","labels":{"app.kubernetes.io/instance":"metrics"}}}]}`, nil
		case "get services -n metrics -l app.kubernetes.io/name=vmsingle,app.kubernetes.io/instance=vm-local -o json":
			return `{"items":[{"metadata":{"name":"vmsingle-vm-local","namespace":"metrics"},"spec":{"ports":[{"port":8428}]}}]}`, nil
		case "--request-timeout=20s get --raw " + grafanaTestProxy + "/api/health":
			if r.unhealthy {
				return `{"database":"failing"}`, nil
			}
			return `{"database":"ok"}`, nil
		case "--request-timeout=20s get --raw " + grafanaTestProxy + "/api/search?type=dash-db&limit=5000":
			if r.missingDashboard {
				return `[{"uid":"soperator-cluster-health"}]`, nil
			}
			return `[{"uid":"soperator-cluster-health"},{"uid":"other-dashboard"},{"uid":"stack-dashboard"}]`, nil
		case "--request-timeout=20s get --raw " + grafanaTestProxy + grafanaDashboardPath:
			variables := `{"name":"cluster","type":"query","query":{"query":"label_values(node_os_info, cluster)"},"current":{"value":["$__all"]},"includeAll":true,"allValue":".*"}`
			if !r.missingDatasourceVariable {
				selection := r.selectedDatasource
				if selection == "" {
					selection = "VictoriaMetrics"
				}
				variables += fmt.Sprintf(`,{"name":"datasource","type":"datasource","query":"prometheus","current":{"value":%q}}`, selection)
			}
			return fmt.Sprintf(`{"spec":{"panels":[{"title":"Soperator Version","targets":[{"refId":"A","instant":true,"datasource":{"type":"prometheus","uid":"${datasource}"},"expr":"group(kube_customresource_slurmcluster_info{cluster=~\"$cluster\",cr_version!=\"\"}) by (cr_version)"}]}],"templating":{"list":[%s]}}}`, variables), nil
		case "--request-timeout=20s get --raw " + grafanaTestProxy + "/api/datasources":
			return `[{"uid":"local-vm","name":"VictoriaMetrics","type":"prometheus","url":"http://vmsingle-vm-local.metrics.svc.cluster.local.:8428"},{"uid":"remote-vm","name":"Remote metrics","type":"prometheus","url":"https://remote.example/vmsingle-vm-local.metrics.svc"},{"uid":"logs","type":"victoriametrics-logs-datasource","url":"http://logs:9428"}]`, nil
		}
		if len(args) == 2 && args[0] == "proxy" {
			return "", r.serveQuery(ctx, strings.TrimPrefix(args[1], "--unix-socket="))
		}
		return "", fmt.Errorf("unexpected kubectl command %q", cmd)
	})
}

func (r *grafanaFixture) serveQuery(ctx context.Context, socket string) error {
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "unix", socket)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		atomic.AddInt32(&r.queries, 1)
		assert.Equal(r.t, http.MethodPost, req.Method)
		assert.Equal(r.t, grafanaTestProxy+"/api/ds/query", req.URL.Path)
		assert.Equal(r.t, "application/json", req.Header.Get("Content-Type"))
		var input struct {
			Queries []grafanaPanelQuery `json:"queries"`
		}
		if !assert.NoError(r.t, json.NewDecoder(req.Body).Decode(&input)) || !assert.Len(r.t, input.Queries, 1) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Equal(r.t, "local-vm", input.Queries[0].Datasource.UID)
		assert.Equal(r.t, `group(kube_customresource_slurmcluster_info{cluster=~".*",cr_version!=""}) by (cr_version)`, input.Queries[0].Expr)
		result := r.queryResponse
		if result == "" {
			result = grafanaVersionResult
		}
		_, _ = fmt.Fprint(w, result)
	})}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
