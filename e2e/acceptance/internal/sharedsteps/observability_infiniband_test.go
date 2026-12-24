package sharedsteps

import (
	"context"
	"math"
	"testing"

	"github.com/cucumber/godog"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func TestInfinibandProfile(t *testing.T) {
	for _, tc := range []struct {
		values string
		skip   bool
	}{
		{`{}`, true},
		{`{"observability":{"infinibandAgent":{"enabled":false}}}`, true},
		{`{"observability":{"infinibandAgent":{"enabled":true},"opentelemetry":{"enabled":false}}}`, true},
		{`{"observability":{"infinibandAgent":{"enabled":true}}}`, false},
	} {
		runtime := &otelLogFixture{profile: tc.values}
		steps := NewObservability(framework.NewKubectlClient(runtime), runtime, "slurm", nil)
		err := steps.requireInfinibandAgent(context.Background())
		if tc.skip {
			require.ErrorIs(t, err, godog.ErrSkip)
		} else {
			require.ErrorContains(t, err, "victoria-metrics-k8s-stack")
		}
	}
}

func TestActiveInfinibandPorts(t *testing.T) {
	ports, err := activeInfinibandPorts("mlx5_2/1 4:\nmlx5_1/1 1:\nmlx5_3/2 4:\n")
	require.NoError(t, err)
	require.Equal(t, []string{"mlx5_2/1", "mlx5_3/2"}, ports)
	_, err = activeInfinibandPorts("mlx5_1/1 1:")
	require.ErrorContains(t, err, "no active")
	_, err = activeInfinibandPorts("invalid")
	require.ErrorContains(t, err, "unexpected")
}

func TestInfinibandSamples(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*infinibandCheck)
		want   string
	}{
		{"zero counters are valid", nil, ""},
		{"local labels", func(c *infinibandCheck) {
			c.public = false
			for _, s := range c.samples {
				delete(s.Metric, "cluster")
			}
		}, ""},
		{"missing port", func(c *infinibandCheck) { c.ports = append(c.ports, "mlx5_3/1") }, "mlx5_3/1"},
		{"missing error series", func(c *infinibandCheck) { c.samples = c.samples[:3] }, ibErrors},
		{"old sample", func(c *infinibandCheck) { c.samples[1].Values[0].Timestamp = 1 }, ibReceived},
		{"same timestamp", func(c *infinibandCheck) { c.samples[2].Values[1].Timestamp = 2000 }, ibTransmitted},
		{"bad sample", func(c *infinibandCheck) { c.samples[2].Values[1].Value = model.SampleValue(math.NaN()) }, "invalid counter"},
		{"no uname", func(c *infinibandCheck) { c.samples = c.samples[1:] }, "node_uname_info"},
		{"different node", func(c *infinibandCheck) { c.samples[0].Metric["nodename"] = "other" }, "node_uname_info"},
		{"different cluster", func(c *infinibandCheck) { c.samples[1].Metric["cluster"] = "other" }, "cluster"},
		{"public label missing", func(c *infinibandCheck) {
			for _, s := range c.samples {
				delete(s.Metric, "cluster")
			}
		}, "identity"},
		{"different host", func(c *infinibandCheck) { c.samples[1].Metric["instance"] = "pod:8889" }, "expected instance"},
		{"wrong source", func(c *infinibandCheck) { c.samples[1].Metric["job"] = "node-exporter" }, "producer"},
		{"duplicate series", func(c *infinibandCheck) {
			duplicate := *c.samples[1]
			duplicate.Metric = duplicate.Metric.Clone()
			duplicate.Metric["pod"] = "second"
			c.samples = append(c.samples, &duplicate)
		}, "duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := &Observability{ib: infinibandCheck{instance: "[fd00::1]:9100", node: "worker", ports: []string{"mlx5_0/1"}, public: true}}
			for _, name := range []string{"node_uname_info", ibReceived, ibTransmitted, ibErrors} {
				labels := model.Metric{"__name__": model.LabelValue(name), "instance": "[fd00::1]:9100", "cluster": "testing"}
				if name == "node_uname_info" {
					labels["nodename"] = "worker"
				} else {
					labels["device"] = "mlx5_0"
					labels["port"] = "1"
					labels["job"] = "soperator-infiniband"
				}
				steps.ib.samples = append(steps.ib.samples, &model.SampleStream{Metric: labels, Values: []model.SamplePair{{Timestamp: 2000}, {Timestamp: 32000}}})
			}
			if tc.change != nil {
				tc.change(&steps.ib)
			}
			err := steps.ib.requireFresh(1000)
			if err == nil {
				err = steps.checkInfinibandLabels()
			}
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}
