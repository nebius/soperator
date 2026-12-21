package sharedsteps

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

const remoteWriteSentBytes = "vmagent_remotewrite_bytes_sent_total"

type remoteWriteSnapshot struct {
	processStart float64
	sentBytes    []float64
}

func parseRemoteWriteSnapshot(raw string, destinations []string) (remoteWriteSnapshot, error) {
	var snapshot remoteWriteSnapshot
	parser := expfmt.NewTextParser(model.LegacyValidation)
	metrics, err := parser.TextToMetricFamilies(strings.NewReader(raw))
	if err != nil {
		return snapshot, errors.New("decode vmagent Prometheus exposition")
	}

	start := metrics["process_start_time_seconds"].GetMetric()
	if len(start) != 1 {
		return snapshot, errors.New("vmagent did not export one process_start_time_seconds series")
	}
	snapshot.processStart = start[0].GetGauge().GetValue() + start[0].GetUntyped().GetValue()
	if snapshot.processStart <= 0 || math.IsNaN(snapshot.processStart) || math.IsInf(snapshot.processStart, 0) {
		return snapshot, errors.New("vmagent exported an invalid process start time")
	}
	sent := metrics[remoteWriteSentBytes].GetMetric()
	if len(sent) != len(destinations) {
		return snapshot, fmt.Errorf("vmagent exported %d remote write destinations, expected %d", len(sent), len(destinations))
	}
	snapshot.sentBytes = make([]float64, len(destinations))
	seen := make([]bool, len(destinations))
	for _, metric := range sent {
		var label string
		for _, pair := range metric.GetLabel() {
			if pair.GetName() == "url" {
				label = pair.GetValue()
				break
			}
		}
		position, destination, ok := strings.Cut(label, ":")
		index, err := strconv.Atoi(position)
		if !ok || err != nil || index < 1 || index > len(destinations) || seen[index-1] {
			return remoteWriteSnapshot{}, errors.New("vmagent exported a missing, invalid or duplicate remote write destination index")
		}
		if destination != "secret-url" && destination != destinations[index-1] {
			return remoteWriteSnapshot{}, fmt.Errorf("vmagent exported an unexpected URL for remote write destination %d", index)
		}
		value := metric.GetCounter().GetValue() + metric.GetUntyped().GetValue()
		if value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
			return remoteWriteSnapshot{}, fmt.Errorf("vmagent exported an invalid sent byte counter for destination %d", index)
		}
		seen[index-1] = true
		snapshot.sentBytes[index-1] = value
	}
	return snapshot, nil
}

func vmAgentRemoteWriteArgsMatch(pod corev1.Pod, destinations []string) bool {
	for _, container := range pod.Spec.Containers {
		if container.Name != vmAgentName {
			continue
		}
		// VictoriaMetrics Operator emits one comma-separated flag. Accept
		// repeated flags as well, preserving their positional URL mapping.
		var values []string
		for _, arg := range container.Args {
			if value, ok := strings.CutPrefix(arg, "-remoteWrite.url="); ok {
				values = append(values, value)
			}
		}
		return len(values) != 0 && strings.Join(values, ",") == strings.Join(destinations, ",")
	}
	return false
}

func (snapshot remoteWriteSnapshot) progressSince(baseline remoteWriteSnapshot) (reset bool, waiting []int) {
	if baseline.processStart != snapshot.processStart || len(baseline.sentBytes) != len(snapshot.sentBytes) {
		return true, nil
	}
	for i, value := range snapshot.sentBytes {
		if value < baseline.sentBytes[i] {
			return true, nil
		}
		if value == baseline.sentBytes[i] {
			waiting = append(waiting, i+1)
		}
	}
	return false, waiting
}

func (s *Observability) requireRemoteWriteDestinations() error {
	var destinations []string
	for i, write := range s.agent.Spec.RemoteWrite {
		dest, err := url.Parse(write.URL)
		if err != nil || dest.Hostname() == "" || (dest.Scheme != "http" && dest.Scheme != "https") {
			return fmt.Errorf("VMAgent has an invalid remote write URL at position %d", i+1)
		}
		destinations = append(destinations, write.URL)
	}
	if len(destinations) == 0 {
		return errors.New("VMAgent has no configured remote write destinations")
	}
	s.destinations = destinations
	return nil
}

func (s *Observability) checkVMStackRemoteWrite(ctx context.Context) error {
	agent, destinations := s.agent, s.destinations
	baselines := make(map[types.UID]remoteWriteSnapshot)
	return s.runtime.WaitFor(ctx, "successful sends to all vmagent remote write destinations", vmStackWait, vmStackPoll, func(ctx context.Context) (bool, error) {
		pods, err := s.readyVMAgentPods(ctx, agent)
		if err != nil {
			return false, err
		}
		var problems []error
		for _, pod := range pods {
			if !vmAgentRemoteWriteArgsMatch(pod, destinations) {
				problems = append(problems, fmt.Errorf("vmagent pod %s does not have the configured remote write URL list", pod.Name))
				continue
			}
			raw, err := s.vmAgentGet(ctx, agent, pod, "/metrics")
			if err != nil {
				problems = append(problems, err)
				continue
			}
			current, err := parseRemoteWriteSnapshot(raw, destinations)
			if err != nil {
				problems = append(problems, fmt.Errorf("vmagent pod %s: %w", pod.Name, err))
				continue
			}
			baseline, observed := baselines[pod.UID]
			reset, waiting := current.progressSince(baseline)
			if !observed || reset {
				baselines[pod.UID] = current
				problems = append(problems, fmt.Errorf("captured a baseline for vmagent pod %s, waiting for successful sends", pod.Name))
				continue
			}
			if len(waiting) != 0 {
				problems = append(problems, fmt.Errorf("vmagent pod %s has no successful sends since baseline for destination positions %v", pod.Name, waiting))
				continue
			}
			s.runtime.Logf("VMAgent pod %s sent data to all %d configured remote write destinations", pod.Name, len(destinations))
		}
		return len(problems) == 0, errors.Join(problems...)
	})
}
