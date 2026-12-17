package sharedsteps

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
)

func TestExpectedScrapePoolsUseKubernetesSelectorsAndPorts(t *testing.T) {
	var agent vmAgent
	agent.Metadata.Namespace = observabilityNamespace
	agent.Spec.SelectAllByDefault = true
	agent.Spec.ScrapeInterval = "20s"
	var monitors []scrapeResource
	require.NoError(t, json.Unmarshal([]byte(`[
		{"kind":"VMServiceScrape","metadata":{"name":"ksm","namespace":"monitoring-system"},
		 "spec":{"selector":{"matchLabels":{"app":"ksm"}},"endpoints":[{"port":"http"},{"port":"metrics"}]}},
		{"kind":"VMPodScrape","metadata":{"name":"slurm","namespace":"monitoring-system"},
		 "spec":{"namespaceSelector":{"matchNames":["soperator"]},"selector":{"matchLabels":{"app":"slurm"}},
		 "podMetricsEndpoints":[{"port":"metrics","path":"/custom"},{"port":"node-exporter"}]}},
		{"kind":"VMNodeScrape","metadata":{"name":"probes","namespace":"monitoring-system"},
		 "spec":{"selector":{"matchLabels":{"kubelet":"true"}},"path":"/metrics/probes","scheme":"https","interval":"30s"}}
	]`), &monitors))

	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "slurm", Namespace: "soperator", Labels: map[string]string{"app": "slurm"}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.4", Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue},
		}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Ports: []corev1.ContainerPort{{Name: "metrics", ContainerPort: 8088}}}},
			InitContainers: []corev1.Container{
				{
					RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways),
					Ports:         []corev1.ContainerPort{{Name: "node-exporter", ContainerPort: 9100}},
				},
				{Ports: []corev1.ContainerPort{{Name: "node-exporter", ContainerPort: 9101}}},
			},
		},
	}
	kubeletNode := corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", Labels: map[string]string{"kubelet": "true"}},
		Status: corev1.NodeStatus{
			Addresses:       []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: "worker"}, {Type: corev1.NodeInternalIP, Address: "fd00::1"}},
			DaemonEndpoints: corev1.NodeDaemonEndpoints{KubeletEndpoint: corev1.DaemonEndpoint{Port: 10250}},
		},
	}
	inv := kubeScrapeInventory{
		pods:  map[types.NamespacedName]corev1.Pod{{Namespace: pod.Namespace, Name: pod.Name}: pod},
		nodes: []corev1.Node{kubeletNode},
		services: []corev1.Service{
			{ObjectMeta: metav1.ObjectMeta{Name: "ksm", Namespace: observabilityNamespace, Labels: map[string]string{"app": "ksm"}}},
			{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: observabilityNamespace, Labels: map[string]string{"app": "other"}}},
		},
		slices: map[string][]discoveryv1.EndpointSlice{"monitoring-system/ksm": {{
			Ports: []discoveryv1.EndpointPort{
				{Name: ptr.To("http"), Port: ptr.To(int32(8080))},
				{Name: ptr.To("metrics"), Port: ptr.To(int32(8081))},
			},
			Endpoints: []discoveryv1.Endpoint{
				{Addresses: []string{"10.0.0.3"}, Conditions: discoveryv1.EndpointConditions{Ready: ptr.To(true)}},
				{Addresses: []string{"10.0.0.33"}, Conditions: discoveryv1.EndpointConditions{Ready: ptr.To(false)}},
			},
		}}},
	}

	got, err := inv.expectedScrapePools(agent, monitors)
	require.NoError(t, err)
	require.Len(t, got, 5)
	require.Equal(t, map[string]struct{}{"http://10.0.0.3:8080/metrics": {}}, got["serviceScrape/monitoring-system/ksm/0"].targets)
	require.Equal(t, map[string]struct{}{"http://10.0.0.3:8081/metrics": {}}, got["serviceScrape/monitoring-system/ksm/1"].targets)
	require.Equal(t, map[string]struct{}{"http://10.0.0.4:8088/custom": {}}, got["podScrape/monitoring-system/slurm/0"].targets)
	require.Equal(t, map[string]struct{}{"http://10.0.0.4:9100/metrics": {}}, got["podScrape/monitoring-system/slurm/1"].targets)
	probes := got["nodeScrape/monitoring-system/probes"]
	require.Equal(t, map[string]struct{}{"https://[fd00::1]:10250/metrics/probes": {}}, probes.targets)
	require.Equal(t, 30*time.Second, probes.interval)
	require.True(t, probes.allowEmpty)
}

func TestExpectedVMAgentServiceScrapeTargets(t *testing.T) {
	const name = "vmagent-metrics-victoria-metrics-k8s-stack"
	const serviceTarget = "http://[fd00::4]:8429/metrics"
	const reloaderTarget = "http://10.0.0.4:8435/metrics"
	var agent vmAgent
	agent.Metadata.Namespace = observabilityNamespace
	agent.Spec.SelectAllByDefault = true
	monitor := scrapeResource{
		Kind:     vmServiceScrapeKind,
		Metadata: metav1.ObjectMeta{Name: name, Namespace: observabilityNamespace},
	}
	monitor.Spec.Selector.MatchLabels = map[string]string{"app": "vmagent"}
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name + "-ready", Namespace: observabilityNamespace, Labels: monitor.Spec.Selector.MatchLabels},
		Status: corev1.PodStatus{
			PodIP:  "10.0.0.4",
			PodIPs: []corev1.PodIP{{IP: "10.0.0.4"}, {IP: "fd00::4"}},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: "vmagent", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8429}}},
			{Name: "config-reloader", Ports: []corev1.ContainerPort{{Name: "reloader-http", ContainerPort: 8435}}},
		}},
	}
	unready := pod
	unready.Name = name + "-unready"
	unready.Status = corev1.PodStatus{PodIP: "10.0.0.5", PodIPs: []corev1.PodIP{{IP: "10.0.0.5"}, {IP: "fd00::5"}}}
	inv := kubeScrapeInventory{
		pods: map[types.NamespacedName]corev1.Pod{
			{Namespace: pod.Namespace, Name: pod.Name}:         pod,
			{Namespace: unready.Namespace, Name: unready.Name}: unready,
		},
		services: []corev1.Service{{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: observabilityNamespace, Labels: monitor.Spec.Selector.MatchLabels},
		}},
		slices: map[string][]discoveryv1.EndpointSlice{observabilityNamespace + "/" + name: {{
			AddressType: discoveryv1.AddressTypeIPv6,
			Ports:       []discoveryv1.EndpointPort{{Name: ptr.To("http"), Port: ptr.To(int32(8429))}},
			Endpoints: []discoveryv1.Endpoint{
				{
					Addresses:  []string{"fd00::4"},
					Conditions: discoveryv1.EndpointConditions{Ready: ptr.To(true)},
					TargetRef:  &corev1.ObjectReference{Kind: "Pod", Name: pod.Name, Namespace: pod.Namespace},
				},
				{
					Addresses:  []string{"fd00::5"},
					Conditions: discoveryv1.EndpointConditions{Ready: ptr.To(false)},
					TargetRef:  &corev1.ObjectReference{Kind: "Pod", Name: unready.Name, Namespace: unready.Namespace},
				},
			},
		}}},
	}
	for _, tc := range []struct {
		name      string
		endpoints []scrapeEndpoint
		want      []string
	}{
		{
			name:      "service port only",
			endpoints: []scrapeEndpoint{{Port: "http"}},
			want:      []string{serviceTarget},
		},
		{
			name:      "container port exposed by the service",
			endpoints: []scrapeEndpoint{{TargetPort: ptr.To(intstr.FromString("http"))}},
			want:      []string{serviceTarget},
		},
		{
			name:      "named reloader port",
			endpoints: []scrapeEndpoint{{Port: "http"}, {TargetPort: ptr.To(intstr.FromString("reloader-http"))}},
			want:      []string{serviceTarget, reloaderTarget},
		},
		{
			name:      "numeric reloader port",
			endpoints: []scrapeEndpoint{{TargetPort: ptr.To(intstr.FromInt32(8435))}},
			want:      []string{reloaderTarget},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			monitor.Spec.Endpoints = tc.endpoints
			got, err := inv.expectedScrapePools(agent, []scrapeResource{monitor})
			require.NoError(t, err)
			require.Len(t, got, len(tc.want))
			for i, address := range tc.want {
				poolName := "serviceScrape/" + observabilityNamespace + "/" + name + "/" + strconv.Itoa(i)
				require.Equal(t, map[string]struct{}{address: {}}, got[poolName].targets, poolName)
			}
		})
	}
}

func TestScrapeValidationRequiresTheExpectedFreshNonemptyTarget(t *testing.T) {
	started := time.Unix(1000, 0)
	now := started.Add(2 * time.Minute)
	const address = "http://10.0.0.3:8080/metrics"
	const pool = "serviceScrape/monitoring-system/ksm/0"
	configured := scrapePools{pool: {
		targets: map[string]struct{}{address: {}}, interval: 20 * time.Second,
	}}
	valid := vmTarget{Pool: pool, URL: address, Health: "up", LastScrape: now.Add(-time.Second), LastSamplesScraped: 1}
	require.NoError(t, configured.validate([]vmTarget{valid}, started, now))
	for _, tc := range []struct {
		name    string
		modify  func(*vmTarget)
		message string
	}{
		{name: "same target count with a different pod", modify: func(t *vmTarget) { t.URL = "http://10.0.0.9:8080/metrics" }, message: "missing target"},
		{name: "stale", modify: func(t *vmTarget) { t.LastScrape = now.Add(-time.Minute) }, message: "lastScrape="},
		{name: "older than observation", modify: func(t *vmTarget) { t.LastScrape = started }, message: "lastScrape="},
		{name: "unhealthy", modify: func(t *vmTarget) { t.Health = "down" }, message: "health=down"},
		{name: "error", modify: func(t *vmTarget) { t.LastError = "timeout" }, message: "scrapeError=true"},
		{name: "empty", modify: func(t *vmTarget) { t.LastSamplesScraped = 0 }, message: "samples=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := valid
			tc.modify(&target)
			require.ErrorContains(t, configured.validate([]vmTarget{target}, started, now), tc.message)
		})
	}
	require.ErrorContains(t, configured.validate([]vmTarget{valid, valid}, started, now), "duplicate target")
	require.ErrorContains(t, configured.validate(nil, started, now), "missing target")

	noSamples := valid
	noSamples.LastSamplesScraped = 0
	optional := configured[pool]
	optional.allowEmpty = true
	require.NoError(t, (scrapePools{pool: optional}).validate([]vmTarget{noSamples}, started, now))
}

func TestScrapeMonitorValidationRequiresPublishedMonitorConversion(t *testing.T) {
	var agent vmAgent
	agent.Metadata.Namespace = observabilityNamespace
	agent.Spec.SelectAllByDefault = true
	ksm := scrapeResource{Kind: vmServiceScrapeKind, Metadata: metav1.ObjectMeta{Name: "metrics-kube-state-metrics", Namespace: observabilityNamespace}}
	original := scrapeResource{Kind: "PodMonitor", Metadata: metav1.ObjectMeta{Name: "exporter", Namespace: "soperator"}}
	require.ErrorContains(t, validateScrapeMonitors(agent, []scrapeResource{ksm}, []scrapeResource{original}, nil), "VMPodScrape soperator/exporter")
	converted := original
	converted.Kind = vmPodScrapeKind
	require.NoError(t, validateScrapeMonitors(agent, []scrapeResource{ksm, converted}, []scrapeResource{original}, nil))
	require.ErrorContains(t, validateScrapeMonitors(agent, []scrapeResource{converted}, nil, nil), "no kube-state-metrics")
}

func TestRemoteWriteSnapshotRequiresEveryConfiguredDestination(t *testing.T) {
	destinations := []string{"https://metrics.example/write", "http://vmsingle:8428/api/v1/write"}
	valid := `vmagent_remotewrite_bytes_sent_total{url="2:secret-url"} 1000
vmagent_remotewrite_bytes_sent_total{url="1:https://metrics.example/write"} 200
process_start_time_seconds 123
`
	baseline, err := parseRemoteWriteSnapshot(valid, destinations)
	require.NoError(t, err)
	require.Equal(t, remoteWriteSnapshot{processStart: 123, sentBytes: []float64{200, 1000}}, baseline)

	for _, tc := range []struct{ old, replacement, message string }{
		{`vmagent_remotewrite_bytes_sent_total{url="2:secret-url"} 1000` + "\n", "", "exported 1 remote write destinations"},
		{"2:secret-url", "1:secret-url", "duplicate"},
		{"2:secret-url", "3:secret-url", "invalid"},
		{"1:https://metrics.example/write", "1:https://unexpected.example/write", "unexpected URL"},
		{" 1000\n", " NaN\n", "invalid sent byte counter"},
		{"process_start_time_seconds 123", "", "process_start_time_seconds"},
	} {
		_, err := parseRemoteWriteSnapshot(strings.Replace(valid, tc.old, tc.replacement, 1), destinations)
		require.ErrorContains(t, err, tc.message)
	}

	current := remoteWriteSnapshot{processStart: 123, sentBytes: []float64{300, 1000}}
	reset, waiting := current.progressSince(baseline)
	require.False(t, reset)
	require.Equal(t, []int{2}, waiting)
	current.sentBytes[1]++
	reset, waiting = current.progressSince(baseline)
	require.False(t, reset)
	require.Empty(t, waiting)

	current.processStart++
	reset, _ = current.progressSince(baseline)
	require.True(t, reset, "a replacement process may already have higher counters")
	current.processStart = baseline.processStart
	current.sentBytes[0] = 10
	reset, _ = current.progressSince(baseline)
	require.True(t, reset, "counter resets require a new baseline")
}

func TestRemoteWriteArgsRequireTheConfiguredOrder(t *testing.T) {
	destinations := []string{"https://metrics.example/write", "http://vmsingle:8428/api/v1/write"}
	container := corev1.Container{
		Name: vmAgentName,
		Args: []string{"-remoteWrite.url=" + strings.Join(destinations, ",")},
	}
	pod := corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{container}}}
	require.True(t, vmAgentRemoteWriteArgsMatch(pod, destinations))
	pod.Spec.Containers[0].Args = []string{"-remoteWrite.url=" + destinations[0], "-remoteWrite.url=" + destinations[1]}
	require.True(t, vmAgentRemoteWriteArgsMatch(pod, destinations))
	pod.Spec.Containers[0].Args = []string{"-remoteWrite.url=" + destinations[1] + "," + destinations[0]}
	require.False(t, vmAgentRemoteWriteArgsMatch(pod, destinations))
}
