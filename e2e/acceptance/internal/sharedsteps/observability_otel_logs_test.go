package sharedsteps

import (
	"context"
	"errors"
	"fmt"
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

type otelLogFixture struct {
	framework.Runtime
	profile     string
	snapshots   []string
	configReads int
	probes      int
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
	}
	return errors.Join(errors.New("observed all counter snapshots without progression"), lastErr)
}

func (r *otelLogFixture) Kubectl() framework.ArgsScope {
	return framework.NewArgsScope(func(_ context.Context, args ...string) (string, error) {
		switch cmd := strings.Join(args, " "); cmd {
		case "get helmreleases -n flux-system -o json":
			if r.profile != "" {
				return fmt.Sprintf(`{"items":[{"metadata":{"name":"soperator-fluxcd","namespace":"flux-system"},"spec":{"chart":{"spec":{"chart":"helm-soperator-fluxcd"}},"values":%s}}]}`, r.profile), nil
			}
			return `{"items":[{"metadata":{"namespace":"flux-system"},"spec":{"chart":{"spec":{"chart":"opentelemetry-collector"}},"releaseName":"opentelemetry-collector-logs","targetNamespace":"logs-system"}}]}`, nil
		case "get pods -n logs-system -l app.kubernetes.io/instance=opentelemetry-collector-logs -o json":
			return `{"items":[{"metadata":{"name":"otel-test","namespace":"logs-system","uid":"test-uid"},
	"spec":{"containers":[{"name":"collector","ports":[{"name":"metrics","containerPort":8888}],"volumeMounts":[{"name":"config","mountPath":"/conf"}]}],
	"volumes":[{"name":"config","configMap":{"name":"collector-relay"}}]},
	"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"name":"collector","ready":true,"containerID":"containerd://test"}]}}]}`, nil
		case "get configmap collector-relay -n logs-system -o json":
			r.configReads++
			return `{"data":{"relay":"service:\n  pipelines:\n    logs/container:\n      receivers: [filelog/pods]\n      exporters: [otlp_http/victoriametrics, otlp]\n    logs:\n      receivers: [otlp]\n      exporters: [debug]\n    metrics:\n      exporters: [prometheus]\n"}}`, nil
		case "--request-timeout=20s get --raw /api/v1/namespaces/logs-system/pods/otel-test:8888/proxy/metrics":
			if r.probes >= len(r.snapshots) {
				return "", errors.New("metrics snapshots exhausted")
			}
			raw := r.snapshots[r.probes]
			r.probes++
			return raw, nil
		default:
			return "", fmt.Errorf("unexpected kubectl command %q", cmd)
		}
	})
}
