package sharedsteps

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/cucumber/godog"
	"github.com/prometheus/common/model"
	corev1 "k8s.io/api/core/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const (
	ibReceived    = "node_infiniband_port_data_received_bytes_total"
	ibTransmitted = "node_infiniband_port_data_transmitted_bytes_total"
	ibErrors      = "node_infiniband_port_errors_received_total"
)

type infinibandCheck struct {
	proxy    string
	instance string
	node     string
	public   bool
	ports    []string
	samples  model.Matrix
}

func (s *Observability) requireInfinibandAgent(ctx context.Context) error {
	releases, err := s.listObservabilityHelmReleases(ctx)
	if err != nil {
		return err
	}
	flags, known, err := s.observabilityProfile(ctx, releases)
	if err != nil {
		return err
	}
	if !known {
		return fmt.Errorf("cannot determine the InfiniBand monitoring profile")
	}
	if !flags.Observability.InfinibandAgent.Enabled || explicitlyDisabled(flags.Observability.OpenTelemetry.Enabled) {
		s.runtime.Logf("InfiniBand collection through the logs agent is disabled")
		return godog.ErrSkip
	}
	stack, err := s.vmStackRelease(ctx, releases)
	if err != nil {
		return err
	}
	services, err := s.localVMSingleServices(ctx, *stack)
	if err != nil {
		return err
	}
	for _, svc := range services {
		if svc.Spec.Type == corev1.ServiceTypeExternalName {
			continue
		}
		for _, port := range svc.Spec.Ports {
			if port.Port == 8428 {
				s.ib.proxy = fmt.Sprintf("/api/v1/namespaces/%s/services/%s:%d/proxy/api/v1/query", svc.Namespace, svc.Name, port.Port)
				s.ib.public = flags.Observability.PublicEndpointEnabled
				return nil
			}
		}
	}
	return fmt.Errorf("no local VMSingle service on port 8428 in %s", stack.targetNamespace())
}

// Read link metadata only. Probing counter files here can itself trigger mlx5 errors.
const ibPortProbe = `set -e
for p in /sys/class/infiniband/*/ports/*; do
    [ -d "$p" ] || continue
    read -r layer < "$p/link_layer"
    [ "$layer" = InfiniBand ] || continue
    read -r state _ < "$p/state"
    dev=${p%/ports/*}
    echo "${dev##*/}/${p##*/} $state"
done`

func (s *Observability) requireInfinibandWorker(ctx context.Context) error {
	workers, err := s.selector.PickGPUWorkers(ctx, 1)
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	worker, err := s.kubectl.WorkerPodForSlurmNode(ctx, workers[0].Name)
	if err != nil {
		return err
	}
	output, err := s.runtime.WorkerPod(worker).Run(ctx, ibPortProbe)
	if err != nil {
		return fmt.Errorf("inspect InfiniBand ports on %s: %w", worker.PodName, err)
	}
	if strings.TrimSpace(output) == "" {
		s.runtime.Logf("GPU worker %s has no InfiniBand ports", worker.PodName)
		return godog.ErrSkip
	}
	s.ib.ports, err = activeInfinibandPorts(output)
	if err != nil {
		return fmt.Errorf("inspect ports on %s: %w", worker.PodName, err)
	}
	var pod corev1.Pod
	if err := s.kubectl.GetJSON(ctx, &pod, "get", "pod", worker.PodName, "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
		return err
	}
	if net.ParseIP(pod.Status.HostIP) == nil {
		return fmt.Errorf("invalid host IP %q for %s", pod.Status.HostIP, worker.PodName)
	}
	s.ib.node = pod.Spec.NodeName
	s.ib.instance = net.JoinHostPort(pod.Status.HostIP, "9100")
	return nil
}

func activeInfinibandPorts(output string) ([]string, error) {
	var ports []string
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.Contains(fields[0], "/") {
			return nil, fmt.Errorf("unexpected InfiniBand port: %q", line)
		}
		if fields[1] == "4:" {
			ports = append(ports, fields[0])
		}
	}
	if len(ports) == 0 {
		return nil, fmt.Errorf("no active InfiniBand port: %s", output)
	}
	return ports, nil
}

func (s *Observability) checkInfinibandCounters(ctx context.Context) error {
	// A range selector returns raw samples, unlike a stepped query which can repeat an old value.
	query := fmt.Sprintf(`{instance=%q,__name__=~"node_uname_info|%s|%s|%s"}[2m]`, s.ib.instance, ibReceived, ibTransmitted, ibErrors)
	endpoint := s.ib.proxy + "?query=" + url.QueryEscape(query)
	started := model.Now()
	return s.runtime.WaitFor(ctx, "InfiniBand samples from "+s.ib.instance, vmStackWait, vmStackPoll, func(ctx context.Context) (bool, error) {
		raw, err := s.runtime.Kubectl().Run(ctx, "--request-timeout=20s", "get", "--raw", endpoint)
		if err != nil {
			return false, fmt.Errorf("query VMSingle: %w", err)
		}
		var response struct {
			Status string `json:"status"`
			Error  string `json:"error"`
			Data   struct {
				Result model.Matrix `json:"result"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(raw), &response); err != nil {
			return false, fmt.Errorf("decode VMSingle samples: %w", err)
		}
		if response.Status != "success" {
			return false, fmt.Errorf("VMSingle query returned %q: %s", response.Status, response.Error)
		}
		// Ignore series left behind by pods that terminated before this scenario.
		s.ib.samples = slices.DeleteFunc(response.Data.Result, func(stream *model.SampleStream) bool {
			return len(stream.Values) == 0 || stream.Values[len(stream.Values)-1].Timestamp < started
		})
		if err := s.ib.requireFresh(started); err != nil {
			return false, err
		}
		return true, nil
	})
}

func (c infinibandCheck) requireFresh(started model.Time) error {
	fresh := make(map[string]bool)
	for _, stream := range c.samples {
		n := len(stream.Values)
		if n < 2 {
			continue
		}
		prev, last := stream.Values[n-2], stream.Values[n-1]
		if prev.Timestamp < started || last.Timestamp <= prev.Timestamp {
			continue
		}
		for _, v := range stream.Values[n-2:] {
			if v.Value < 0 || math.IsNaN(float64(v.Value)) || math.IsInf(float64(v.Value), 0) {
				return fmt.Errorf("invalid counter %s for %s", v.Value, stream.Metric)
			}
		}
		name := string(stream.Metric[model.MetricNameLabel])
		if name == "node_uname_info" {
			fresh[name] = true
			continue
		}
		fresh[ibSeriesKey(stream.Metric)] = true
	}
	if !fresh["node_uname_info"] {
		return fmt.Errorf("missing two new node_uname_info samples for %s", c.instance)
	}
	for _, port := range c.ports {
		for _, name := range []string{ibReceived, ibTransmitted, ibErrors} {
			if !fresh[port+"/"+name] {
				return fmt.Errorf("missing two new %s samples for %s on %s", name, port, c.instance)
			}
		}
	}
	return nil
}

func ibSeriesKey(m model.Metric) string {
	return fmt.Sprintf("%s/%s/%s", m["device"], m["port"], m[model.MetricNameLabel])
}

func (s *Observability) checkInfinibandLabels() error {
	seen := make(map[string]bool)
	var cluster model.LabelValue
	for _, stream := range s.ib.samples {
		m := stream.Metric
		if string(m["instance"]) != s.ib.instance {
			return fmt.Errorf("expected instance %s, got %s", s.ib.instance, m)
		}
		if m[model.MetricNameLabel] == "node_uname_info" {
			if seen["uname"] || string(m["nodename"]) != s.ib.node {
				return fmt.Errorf("expected one node_uname_info for %s on %s, got %s", s.ib.node, s.ib.instance, m)
			}
			cluster = m["cluster"]
			seen["uname"] = true
		}
	}
	if !seen["uname"] || (s.ib.public && cluster == "") {
		return fmt.Errorf("missing node_exporter identity for %s", s.ib.instance)
	}
	for _, stream := range s.ib.samples {
		m := stream.Metric
		if m[model.MetricNameLabel] == "node_uname_info" {
			continue
		}
		if m["job"] != "soperator-infiniband" {
			return fmt.Errorf("unexpected InfiniBand producer for %s", m)
		}
		if m["device"] == "" || m["port"] == "" || m["cluster"] != cluster {
			return fmt.Errorf("expected device, port and cluster %q for %s", cluster, m)
		}
		key := ibSeriesKey(m)
		if seen[key] {
			return fmt.Errorf("duplicate InfiniBand series for %s on %s", key, s.ib.instance)
		}
		seen[key] = true
	}
	return nil
}
