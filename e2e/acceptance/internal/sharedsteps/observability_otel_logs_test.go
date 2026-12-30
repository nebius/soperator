package sharedsteps

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func TestOTelLogFlow(t *testing.T) {
	baseline := otelLogMetrics(8, 12, 7)
	for _, tc := range []struct {
		name      string
		snapshots []string
		wantError string
	}{
		{name: "ingestion and both exporters progress", snapshots: []string{baseline, otelLogMetrics(9, 13, 8)}},
		{name: "no ingestion despite continued sending", snapshots: []string{baseline, otelLogMetrics(8, 13, 8)}, wantError: "accepted log record counter did not increase"},
		{name: "debug-only ingestion despite continued sending", snapshots: []string{baseline, otelLogMetrics(8, 13, 8) + "otelcol_receiver_accepted_log_records{receiver=\"otlp\"} 1\n"}, wantError: "accepted log record counter did not increase"},
		{name: "one exporter stalls", snapshots: []string{baseline, otelLogMetrics(9, 13, 7)}, wantError: "no successful sends by exporter(s) otlp"},
		{name: "one configured exporter has no sent series", snapshots: []string{baseline, otelLogMetrics(9, 13, -1)}, wantError: "no successful sends by exporter(s) otlp"},
		{name: "counter reset", snapshots: []string{baseline, otelLogMetrics(1, 1, 1), otelLogMetrics(1, 1, 1)}, wantError: "accepted log record counter did not increase"},
		{name: "progress after reset", snapshots: []string{baseline, otelLogMetrics(1, 1, 1), otelLogMetrics(2, 2, 2)}},
		{name: "counters first appear after baseline", snapshots: []string{"", otelLogMetrics(1, 1, 1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &otelLogFixture{snapshots: tc.snapshots}
			steps := NewObservability(framework.NewKubectlClient(runtime), runtime, "slurm", nil)
			ctx := context.Background()
			require.NoError(t, steps.requireOTelLogCollector(ctx, "logs"))
			err := steps.checkOTelLogFlow(ctx)
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
			require.Equal(t, len(tc.snapshots), runtime.probes)
			require.Equal(t, 1, runtime.configReads)
		})
	}
}

func TestOTelJailLogFlow(t *testing.T) {
	baseline := otelJailLogMetrics(8, 50, 12, 7)
	const jobLog = `{"job_id":"42","log_type":"task_prolog","slurm_node_name":"worker-0"}`
	for _, tc := range []struct {
		name        string
		snapshots   []string
		workerState string
		jobLog      string
		wantError   string
		wantJobs    int
		wantQueries int
	}{
		{
			name:        "waits for all exporters and the job log",
			snapshots:   []string{baseline, otelJailLogMetrics(9, 50, 13, 7), otelJailLogMetrics(9, 50, 13, 8)},
			jobLog:      jobLog,
			wantJobs:    1,
			wantQueries: 1,
		},
		{
			name:        "health-check traffic alone is insufficient",
			snapshots:   []string{baseline, otelJailLogMetrics(8, 51, 13, 8)},
			wantError:   "no task prolog log for Slurm job 42 on worker-0 in VictoriaLogs",
			wantJobs:    1,
			wantQueries: 1,
		},
		{
			name:        "a different job's log is insufficient",
			snapshots:   []string{baseline, otelJailLogMetrics(9, 50, 13, 8)},
			jobLog:      strings.Replace(jobLog, `"42"`, `"43"`, 1),
			wantError:   `VictoriaLogs returned job "43"`,
			wantJobs:    1,
			wantQueries: 1,
		},
		{
			name:        "a serial caller rejects a powered-down worker before collecting a baseline",
			workerState: "IDLE+POWERED_DOWN",
			wantError:   "select active idle worker for jail log job",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &otelLogFixture{
				collector: "jail-logs", snapshots: tc.snapshots, workerState: tc.workerState, jobLog: tc.jobLog,
			}
			kubectl := framework.NewKubectlClient(runtime)
			selector := framework.NewWorkerSelector(kubectl, framework.NewSlurmClient(runtime), "slurm")
			steps := NewObservability(kubectl, runtime, "slurm", selector)

			require.NoError(t, steps.requireOTelLogCollector(t.Context(), "jail-logs"))
			err := steps.checkOTelJailLogFlow(t.Context())
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
			require.Equal(t, len(tc.snapshots), runtime.probes)
			require.Equal(t, tc.wantJobs, runtime.configReads)
			require.Equal(t, tc.wantJobs, runtime.jobs)
			require.Equal(t, tc.wantQueries, runtime.logQueries)
		})
	}
}

func TestOTelLogCollectorChecksProfileWhenReleaseIsMissing(t *testing.T) {
	for _, tc := range []struct {
		role   string
		values string
		skip   bool
	}{
		{role: "logs", values: `{"observability":{"enabled":false}}`, skip: true},
		{role: "events", values: `{"observability":{"opentelemetry":{"enabled":false}}}`, skip: true},
		{role: "jail-logs", values: `{"observability":{"opentelemetry":{"jailLogs":{"enabled":false}}}}`, skip: true},
		{role: "jail-logs", values: `{"observability":{"opentelemetry":{"logs":{"values":{"jailLogs":{"enabled":false}}}}}}`, skip: true},
		{role: "jail-logs", values: `{"observability":{"opentelemetry":{"jailLogs":{"enabled":true}}}}`},
		{role: "logs", values: `{}`},
	} {
		t.Run(tc.role+" "+tc.values, func(t *testing.T) {
			runtime := &otelLogFixture{profile: tc.values}
			steps := NewObservability(framework.NewKubectlClient(runtime), runtime, "slurm", nil)
			err := steps.requireOTelLogCollector(context.Background(), tc.role)
			if tc.skip {
				require.ErrorIs(t, err, godog.ErrSkip)
			} else {
				require.ErrorContains(t, err, "find OpenTelemetry HelmRelease")
			}
		})
	}
}

func otelLogMetrics(accepted, local, cloud int) string {
	raw := fmt.Sprintf(`# TYPE otelcol_receiver_accepted_log_records counter
otelcol_receiver_accepted_log_records{receiver="filelog/pods"} %d
# TYPE otelcol_exporter_sent_log_records_total counter
otelcol_exporter_sent_log_records_total{exporter="otlp_http/victoriametrics"} %d
`, accepted, local)
	if cloud >= 0 {
		raw += fmt.Sprintf("otelcol_exporter_sent_log_records_total{exporter=\"otlp\"} %d\n", cloud)
	}
	return raw
}

func otelJailLogMetrics(workload, health, local, cloud int) string {
	return fmt.Sprintf(`# TYPE otelcol_receiver_accepted_log_records counter
otelcol_receiver_accepted_log_records{receiver="filelog"} %d
otelcol_receiver_accepted_log_records{receiver="filelog/health_checker"} %d
# TYPE otelcol_exporter_sent_log_records_total counter
otelcol_exporter_sent_log_records_total{exporter="otlp_http/victorialogs"} %d
otelcol_exporter_sent_log_records_total{exporter="otlp"} %d
`, workload, health, local, cloud)
}

type otelLogFixture struct {
	framework.Runtime
	profile     string
	collector   string
	workerState string
	jobLog      string
	snapshots   []string
	configReads int
	probes      int
	jobs        int
	logQueries  int
}

func (*otelLogFixture) Logf(string, ...any) {}

func (r *otelLogFixture) WaitFor(ctx context.Context, _ string, _, _ time.Duration, condition func(context.Context) (bool, error)) error {
	var lastErr error
	for range r.snapshots {
		ok, err := condition(ctx)
		if ok {
			return err
		}
		lastErr = err
		if r.probes == len(r.snapshots) {
			break
		}
	}
	return errors.Join(errors.New("observed all counter snapshots without progression"), lastErr)
}

func (r *otelLogFixture) Controller() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		switch command {
		case "sinfo -hN -p main -o '%N'":
			return "worker-0\n", nil
		case "scontrol -o show node 'worker-0'":
			state := r.workerState
			if state == "" {
				state = "IDLE"
			}
			return fmt.Sprintf("NodeName=worker-0 State=%s\n", state), nil
		default:
			return "", fmt.Errorf("unexpected controller command %q", command)
		}
	})
}

func (r *otelLogFixture) Jail() framework.CommandScope {
	return framework.NewCommandScope(func(_ context.Context, command string) (string, error) {
		if !strings.HasPrefix(command, "'env' 'srun' ") ||
			!strings.Contains(command, "'--nodelist=worker-0'") ||
			!strings.HasSuffix(command, "'--' 'printenv' 'SLURM_JOB_ID'") {
			return "", fmt.Errorf("unexpected jail command %q", command)
		}
		if r.probes != 1 {
			return "", fmt.Errorf("run smoke job after %d scrapes, expected one baseline", r.probes)
		}
		r.jobs++
		return "42\n", nil
	})
}

func (r *otelLogFixture) Kubectl() framework.ArgsScope {
	return framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
		switch cmd := strings.Join(args, " "); cmd {
		case "get helmreleases -n flux-system -o json":
			if r.profile != "" {
				return fmt.Sprintf(`{"items":[{"metadata":{"name":"soperator-fluxcd","namespace":"flux-system"},"spec":{"chart":{"spec":{"chart":"helm-soperator-fluxcd"}},"values":%s}}]}`, r.profile), nil
			}
			collector := r.collector
			if collector == "" {
				collector = "logs"
			}
			return fmt.Sprintf(`{"items":[{"metadata":{"namespace":"flux-system"},"spec":{"chart":{"spec":{"chart":"opentelemetry-collector"}},"releaseName":"opentelemetry-collector-%s","targetNamespace":"logs-system"}}]}`, collector), nil
		case "get nodesets -n soperator -o json":
			return `{"items":[{"metadata":{"name":"worker"},"spec":{"replicas":1}}]}`, nil
		case "get pods -n soperator -l slurm.nebius.ai/worker=true -o json":
			return `{"items":[{"metadata":{"name":"worker-0"},"spec":{"hostname":"worker-0","nodeName":"host-0"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`, nil
		case "get pods -n logs-system -l app.kubernetes.io/instance=opentelemetry-collector-logs -o json",
			"get pods -n logs-system -l app.kubernetes.io/instance=opentelemetry-collector-jail-logs --field-selector=spec.nodeName=host-0 -o json":
			return `{"items":[` + otelLogFixturePod + `]}`, nil
		case "get pod otel-test -n logs-system -o json":
			return otelLogFixturePod, nil
		case "get configmap collector-relay -n logs-system -o json":
			r.configReads++
			if r.collector == "jail-logs" {
				return `{"data":{"relay":"service:\n  pipelines:\n    logs:\n      receivers: [filelog, filelog/health_checker]\n      exporters: [otlp_http/victorialogs, otlp]\n"}}`, nil
			}
			return `{"data":{"relay":"service:\n  pipelines:\n    logs/container:\n      receivers: [filelog/pods]\n      exporters: [otlp_http/victoriametrics, otlp]\n    logs:\n      receivers: [otlp]\n      exporters: [debug]\n    metrics:\n      exporters: [prometheus]\n"}}`, nil
		case "--request-timeout=20s get --raw /api/v1/namespaces/logs-system/pods/otel-test:8888/proxy/metrics":
			if r.probes >= len(r.snapshots) {
				return "", errors.New("metrics snapshots exhausted")
			}
			raw := r.snapshots[r.probes]
			r.probes++
			return raw, nil
		default:
			const prefix = "--request-timeout=20s get --raw /api/v1/namespaces/logs-system/services/vm-logs-victoria-logs-single-server:9428/proxy/select/logsql/query?"
			rawQuery, ok := strings.CutPrefix(cmd, prefix)
			if !ok {
				return "", fmt.Errorf("unexpected kubectl command %q", cmd)
			}
			query, err := url.ParseQuery(rawQuery)
			if err != nil {
				return "", err
			}
			if query.Get("query") != `log_type:="task_prolog" job_id:="42" slurm_node_name:="worker-0"` || query.Get("limit") != "1" {
				return "", fmt.Errorf("unexpected VictoriaLogs query %q", rawQuery)
			}
			if _, err := time.Parse(time.RFC3339, query.Get("start")); err != nil {
				return "", fmt.Errorf("read VictoriaLogs query start time: %w", err)
			}
			r.logQueries++
			return r.jobLog, nil
		}
	})
}

const otelLogFixturePod = `{"metadata":{"name":"otel-test","namespace":"logs-system","uid":"test-uid"},
	"spec":{"containers":[{"name":"collector","ports":[{"name":"metrics","containerPort":8888}],"volumeMounts":[{"name":"config","mountPath":"/conf"}]}],
	"volumes":[{"name":"config","configMap":{"name":"collector-relay"}}]},
	"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"name":"collector","ready":true,"containerID":"containerd://test"}]}}`
