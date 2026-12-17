package sharedsteps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
)

const (
	vmServiceScrapeKind = "VMServiceScrape"
	vmPodScrapeKind     = "VMPodScrape"
	vmNodeScrapeKind    = "VMNodeScrape"
)

type scrapeResource struct {
	Kind     string            `json:"kind"`
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		Selector          metav1.LabelSelector `json:"selector"`
		NamespaceSelector struct {
			Any        bool     `json:"any"`
			MatchNames []string `json:"matchNames"`
		} `json:"namespaceSelector"`
		Endpoints           []scrapeEndpoint `json:"endpoints"`
		PodMetricsEndpoints []scrapeEndpoint `json:"podMetricsEndpoints"`
		scrapeEndpoint
	} `json:"spec"`
}

type scrapeEndpoint struct {
	Port       string              `json:"port"`
	PortNumber *int32              `json:"portNumber"`
	TargetPort *intstr.IntOrString `json:"targetPort"`
	Scheme     string              `json:"scheme"`
	Path       string              `json:"path"`
	Interval   string              `json:"interval"`
}

func (e scrapeEndpoint) matchesPort(name string, number int32) bool {
	switch {
	case e.Port != "":
		return e.Port == name
	case e.PortNumber != nil:
		return *e.PortNumber == number
	case e.TargetPort != nil && e.TargetPort.Type == intstr.String:
		return e.TargetPort.StrVal == name
	case e.TargetPort != nil:
		return e.TargetPort.IntVal == number
	default:
		return true
	}
}

func (m scrapeResource) includesNamespace(namespace string, ignoreNamespaceSelectors bool) bool {
	if ignoreNamespaceSelectors {
		return namespace == m.Metadata.Namespace
	}
	if m.Spec.NamespaceSelector.Any {
		return true
	}
	if len(m.Spec.NamespaceSelector.MatchNames) == 0 {
		return namespace == m.Metadata.Namespace
	}
	return slices.Contains(m.Spec.NamespaceSelector.MatchNames, namespace)
}

type kubeScrapeInventory struct {
	nodes      []corev1.Node
	services   []corev1.Service
	slices     map[string][]discoveryv1.EndpointSlice
	pods       map[types.NamespacedName]corev1.Pod
	namespaces map[string]labels.Set
}

func (s *Observability) kubeScrapeInventory(ctx context.Context) (kubeScrapeInventory, error) {
	var nodes corev1.NodeList
	var namespaces corev1.NamespaceList
	var workloads observationList[json.RawMessage]
	var inv kubeScrapeInventory
	if err := s.kubectl.GetJSON(ctx, &nodes, "get", "nodes", "-o", "json"); err != nil {
		return inv, fmt.Errorf("list Kubernetes nodes for scrape discovery: %w", err)
	}
	if err := s.kubectl.GetJSON(ctx, &namespaces, "get", "namespaces", "-o", "json"); err != nil {
		return inv, fmt.Errorf("list Kubernetes namespaces for scrape discovery: %w", err)
	}
	if err := s.kubectl.GetJSON(ctx, &workloads, "get", "services,endpointslices.discovery.k8s.io,pods", "-A", "-o", "json"); err != nil {
		return inv, fmt.Errorf("list Kubernetes endpoints for scrape discovery: %w", err)
	}
	inv.nodes = nodes.Items
	inv.namespaces = make(map[string]labels.Set, len(namespaces.Items))
	inv.slices = make(map[string][]discoveryv1.EndpointSlice)
	inv.pods = make(map[types.NamespacedName]corev1.Pod)
	for _, namespace := range namespaces.Items {
		inv.namespaces[namespace.Name] = namespace.Labels
	}
	for _, raw := range workloads.Items {
		if err := inv.addWorkload(raw); err != nil {
			return inv, fmt.Errorf("decode Kubernetes resource for scrape discovery: %w", err)
		}
	}
	return inv, nil
}

func (inv *kubeScrapeInventory) addWorkload(raw json.RawMessage) error {
	var typeMeta metav1.TypeMeta
	if err := json.Unmarshal(raw, &typeMeta); err != nil {
		return err
	}
	switch typeMeta.Kind {
	case "Service":
		var service corev1.Service
		if err := json.Unmarshal(raw, &service); err != nil {
			return err
		}
		inv.services = append(inv.services, service)
	case "EndpointSlice":
		var slice discoveryv1.EndpointSlice
		if err := json.Unmarshal(raw, &slice); err != nil {
			return err
		}
		key := slice.Namespace + "/" + slice.Labels[discoveryv1.LabelServiceName]
		inv.slices[key] = append(inv.slices[key], slice)
	case "Pod":
		var pod corev1.Pod
		if err := json.Unmarshal(raw, &pod); err != nil {
			return err
		}
		inv.pods[types.NamespacedName{Namespace: pod.Namespace, Name: pod.Name}] = pod
	default:
		return fmt.Errorf("unexpected resource kind %q", typeMeta.Kind)
	}
	return nil
}

func (a vmAgent) selectsScrape(m scrapeResource, namespaces map[string]labels.Set) (bool, error) {
	var objectSelector, namespaceSelector *metav1.LabelSelector
	switch m.Kind {
	case vmServiceScrapeKind:
		objectSelector, namespaceSelector = a.Spec.ServiceSelector, a.Spec.ServiceNamespaceSelector
	case vmPodScrapeKind:
		objectSelector, namespaceSelector = a.Spec.PodSelector, a.Spec.PodNamespaceSelector
	case vmNodeScrapeKind:
		objectSelector, namespaceSelector = a.Spec.NodeSelector, a.Spec.NodeNamespaceSelector
	default:
		return false, fmt.Errorf("unexpected scrape resource kind %q", m.Kind)
	}
	if objectSelector == nil && namespaceSelector == nil {
		return a.Spec.SelectAllByDefault, nil
	}
	if namespaceSelector == nil {
		if m.Metadata.Namespace != a.Metadata.Namespace {
			return false, nil
		}
	} else {
		selector, err := metav1.LabelSelectorAsSelector(namespaceSelector)
		if err != nil {
			return false, err
		}
		if !selector.Matches(namespaces[m.Metadata.Namespace]) {
			return false, nil
		}
	}
	if objectSelector == nil {
		return true, nil
	}
	selector, err := metav1.LabelSelectorAsSelector(objectSelector)
	if err != nil {
		return false, err
	}
	return selector.Matches(labels.Set(m.Metadata.Labels)), nil
}

type scrapePool struct {
	targets    map[string]struct{}
	interval   time.Duration
	allowEmpty bool
}

type scrapePools map[string]scrapePool

func (inv kubeScrapeInventory) expectedScrapePools(agent vmAgent, resources []scrapeResource) (scrapePools, error) {
	pools := make(scrapePools)
	for _, monitor := range resources {
		if monitor.Metadata.DeletionTimestamp != nil {
			continue
		}
		selected, err := agent.selectsScrape(monitor, inv.namespaces)
		if err != nil {
			return nil, fmt.Errorf("select %s %s/%s: %w", monitor.Kind, monitor.Metadata.Namespace, monitor.Metadata.Name, err)
		}
		if !selected {
			continue
		}
		prefix := monitor.Metadata.Namespace + "/" + monitor.Metadata.Name
		selector, err := metav1.LabelSelectorAsSelector(&monitor.Spec.Selector)
		if err != nil {
			return nil, fmt.Errorf("parse selector for %s: %w", prefix, err)
		}
		switch monitor.Kind {
		case vmServiceScrapeKind:
			for i, endpoint := range monitor.Spec.Endpoints {
				pool := newScrapePool(agent, endpoint)
				inv.addServiceTargets(pool.targets, monitor, selector, endpoint, agent.Spec.IgnoreNamespaceSelectors)
				if len(pool.targets) == 0 && strings.Contains(monitor.Metadata.Name, "dcgm-exporter") && !inv.hasGPU() {
					continue
				}
				pools["serviceScrape/"+prefix+"/"+strconv.Itoa(i)] = pool
			}
		case vmPodScrapeKind:
			for i, endpoint := range monitor.Spec.PodMetricsEndpoints {
				pool := newScrapePool(agent, endpoint)
				inv.addPodTargets(pool.targets, monitor, selector, endpoint, agent.Spec.IgnoreNamespaceSelectors)
				pools["podScrape/"+prefix+"/"+strconv.Itoa(i)] = pool
			}
		case vmNodeScrapeKind:
			endpoint := monitor.Spec.scrapeEndpoint
			pool := newScrapePool(agent, endpoint)
			inv.addNodeTargets(pool.targets, selector, endpoint)
			pools["nodeScrape/"+prefix] = pool
		}
	}
	if len(pools) == 0 {
		return nil, errors.New("VMAgent has no configured service, pod or node scrape pools")
	}
	return pools, nil
}

func newScrapePool(agent vmAgent, endpoint scrapeEndpoint) scrapePool {
	interval := endpoint.Interval
	if interval == "" {
		interval = agent.Spec.ScrapeInterval
	}
	duration, err := time.ParseDuration(interval)
	if err != nil || duration <= 0 {
		duration = 30 * time.Second
	}
	return scrapePool{
		targets:  make(map[string]struct{}),
		interval: duration,
		// These endpoints may legitimately return no samples on an idle cluster.
		allowEmpty: endpoint.Path == "/metrics/jobs-users-accts" || endpoint.Path == "/metrics/probes",
	}
}

func (inv kubeScrapeInventory) addServiceTargets(targets map[string]struct{}, monitor scrapeResource, selector labels.Selector, endpoint scrapeEndpoint, ignoreNamespaces bool) {
	usesTargetPort := endpoint.Port == "" && endpoint.PortNumber == nil && endpoint.TargetPort != nil
	for _, service := range inv.services {
		if !monitor.includesNamespace(service.Namespace, ignoreNamespaces) || !selector.Matches(labels.Set(service.Labels)) {
			continue
		}
		for _, slice := range inv.slices[service.Namespace+"/"+service.Name] {
			for _, item := range slice.Endpoints {
				if !ptr.Deref(item.Conditions.Ready, true) {
					continue
				}
				if usesTargetPort {
					inv.addServicePodTargets(targets, endpoint, slice.Ports, item)
					continue
				}
				for _, port := range slice.Ports {
					if port.Port == nil || !endpoint.matchesPort(ptr.Deref(port.Name, ""), *port.Port) {
						continue
					}
					for _, address := range item.Addresses {
						targets[endpoint.address(address, *port.Port)] = struct{}{}
					}
				}
			}
		}
	}
}

func (inv kubeScrapeInventory) addServicePodTargets(targets map[string]struct{}, endpoint scrapeEndpoint, servicePorts []discoveryv1.EndpointPort, item discoveryv1.Endpoint) {
	ref := item.TargetRef
	if ref == nil || ref.Kind != "Pod" {
		return
	}
	pod, ok := inv.pods[types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}]
	if !ok {
		return
	}
	for _, port := range endpoint.matchingPodPorts(pod) {
		if slices.ContainsFunc(servicePorts, func(servicePort discoveryv1.EndpointPort) bool {
			return servicePort.Port != nil && *servicePort.Port == port
		}) {
			for _, address := range item.Addresses {
				targets[endpoint.address(address, port)] = struct{}{}
			}
		} else if pod.Status.PodIP != "" {
			// Kubernetes scrape discovery uses the pod IP for additional container ports.
			targets[endpoint.address(pod.Status.PodIP, port)] = struct{}{}
		}
	}
}

func (inv kubeScrapeInventory) addPodTargets(targets map[string]struct{}, monitor scrapeResource, selector labels.Selector, endpoint scrapeEndpoint, ignoreNamespaces bool) {
	for _, pod := range inv.pods {
		if !monitor.includesNamespace(pod.Namespace, ignoreNamespaces) || !selector.Matches(labels.Set(pod.Labels)) ||
			!observationPodReady(pod) || pod.Status.PodIP == "" {
			continue
		}
		for _, port := range endpoint.matchingPodPorts(pod) {
			targets[endpoint.address(pod.Status.PodIP, port)] = struct{}{}
		}
	}
}

func (e scrapeEndpoint) matchingPodPorts(pod corev1.Pod) []int32 {
	// Native Kubernetes sidecars live in initContainers and expose ports
	// for the lifetime of the pod, including the Slurm node-exporter.
	containers := slices.Clone(pod.Spec.Containers)
	for _, container := range pod.Spec.InitContainers {
		if ptr.Deref(container.RestartPolicy, "") == corev1.ContainerRestartPolicyAlways {
			containers = append(containers, container)
		}
	}
	var ports []int32
	for _, container := range containers {
		for _, port := range container.Ports {
			if e.matchesPort(port.Name, port.ContainerPort) {
				ports = append(ports, port.ContainerPort)
			}
		}
	}
	return ports
}

func (inv kubeScrapeInventory) addNodeTargets(targets map[string]struct{}, selector labels.Selector, endpoint scrapeEndpoint) {
	for _, node := range inv.nodes {
		if !selector.Matches(labels.Set(node.Labels)) {
			continue
		}
		if host := kubernetesScrapeNodeAddress(node.Status.Addresses); host != "" {
			targets[endpoint.address(host, node.Status.DaemonEndpoints.KubeletEndpoint.Port)] = struct{}{}
		}
	}
}

func kubernetesScrapeNodeAddress(addresses []corev1.NodeAddress) string {
	// Kubernetes node discovery in vmagent picks the first address of the highest priority type.
	for _, kind := range []corev1.NodeAddressType{
		corev1.NodeInternalIP, corev1.NodeInternalDNS, corev1.NodeExternalIP,
		corev1.NodeExternalDNS, "LegacyHostIP", corev1.NodeHostName,
	} {
		for _, address := range addresses {
			if address.Type == kind {
				return address.Address
			}
		}
	}
	return ""
}

func (inv kubeScrapeInventory) hasGPU() bool {
	for _, node := range inv.nodes {
		gpu := node.Status.Capacity[corev1.ResourceName("nvidia.com/gpu")]
		if gpu.Sign() > 0 {
			return true
		}
	}
	return false
}

func (endpoint scrapeEndpoint) address(host string, port int32) string {
	scheme := endpoint.Scheme
	if scheme == "" {
		scheme = "http"
	}
	path := endpoint.Path
	if path == "" {
		path = "/metrics"
	}
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(int(port))) + path
}

type vmTarget struct {
	Pool               string    `json:"scrapePool"`
	URL                string    `json:"scrapeUrl"`
	Health             string    `json:"health"`
	LastError          string    `json:"lastError"`
	LastScrape         time.Time `json:"lastScrape"`
	LastSamplesScraped int       `json:"lastSamplesScraped"`
}

func (p scrapePools) validate(actual []vmTarget, started, now time.Time) error {
	matched := make(map[string]map[string]struct{}, len(p))
	var issues []string
	for _, target := range actual {
		pool, expected := p[target.Pool]
		if !expected {
			if strings.HasPrefix(target.Pool, "serviceScrape/") || strings.HasPrefix(target.Pool, "podScrape/") || strings.HasPrefix(target.Pool, "nodeScrape/") {
				issues = append(issues, "unexpected scrape pool "+target.Pool)
			}
			continue
		}
		address, err := scrapeTargetAddress(target.URL)
		if err != nil {
			issues = append(issues, fmt.Sprintf("%s has an invalid scrape URL", target.Pool))
			continue
		}
		if _, ok := pool.targets[address]; !ok {
			issues = append(issues, fmt.Sprintf("unexpected target %s in %s", address, target.Pool))
			continue
		}
		if matched[target.Pool] == nil {
			matched[target.Pool] = make(map[string]struct{}, len(pool.targets))
		}
		if _, duplicate := matched[target.Pool][address]; duplicate {
			issues = append(issues, fmt.Sprintf("duplicate target %s in %s", address, target.Pool))
		}
		matched[target.Pool][address] = struct{}{}
		if target.Health != "up" || target.LastError != "" ||
			!target.LastScrape.After(started) || now.Sub(target.LastScrape) > 2*pool.interval+vmStackPoll ||
			(target.LastSamplesScraped <= 0 && !pool.allowEmpty) {
			issues = append(issues, fmt.Sprintf("%s %s health=%s scrapeError=%t lastScrape=%s samples=%d",
				target.Pool, address, target.Health, target.LastError != "", target.LastScrape.Format(time.RFC3339), target.LastSamplesScraped))
		}
	}
	for name, pool := range p {
		if len(pool.targets) == 0 {
			issues = append(issues, fmt.Sprintf("%s selects no ready Kubernetes endpoints", name))
		}
		for address := range pool.targets {
			if _, found := matched[name][address]; !found {
				issues = append(issues, fmt.Sprintf("missing target %s in %s", address, name))
			}
		}
	}
	if len(issues) == 0 {
		return nil
	}
	slices.Sort(issues)
	return fmt.Errorf("%d scrape target issues: %s", len(issues), strings.Join(issues[:min(len(issues), 12)], "; "))
}

func scrapeTargetAddress(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("invalid HTTP scrape URL")
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(u.Hostname(), port) + u.Path, nil
}

func (s *Observability) checkVMStackScrapeMonitors(ctx context.Context) error {
	var monitors observationList[scrapeResource]
	if err := s.kubectl.GetJSON(ctx, &monitors, "get",
		"vmservicescrapes.operator.victoriametrics.com,vmpodscrapes.operator.victoriametrics.com,vmnodescrapes.operator.victoriametrics.com",
		"-A", "-o", "json"); err != nil {
		return fmt.Errorf("list VictoriaMetrics scrape resources: %w", err)
	}
	inventory, err := s.kubeScrapeInventory(ctx)
	if err != nil {
		return err
	}
	if err := s.requireScrapeMonitors(ctx, s.agent, monitors.Items, inventory.namespaces); err != nil {
		return err
	}
	pools, err := inventory.expectedScrapePools(s.agent, monitors.Items)
	if err != nil {
		return err
	}
	s.pools = pools
	return nil
}

func (s *Observability) checkVMStackScraping(ctx context.Context) error {
	agent, pools := s.agent, s.pools
	started := time.Now()
	timeout := vmStackWait
	for _, pool := range pools {
		timeout = max(timeout, 2*pool.interval+2*vmStackPoll)
	}
	return s.runtime.WaitFor(ctx, "fresh vmagent scrapes", timeout, vmStackPoll, func(ctx context.Context) (bool, error) {
		pods, err := s.readyVMAgentPods(ctx, agent)
		if err != nil {
			return false, err
		}
		var problems []error
		for _, pod := range pods {
			raw, err := s.vmAgentGet(ctx, agent, pod, "/api/v1/targets")
			if err != nil {
				problems = append(problems, err)
				continue
			}
			var response struct {
				Status string `json:"status"`
				Data   struct {
					ActiveTargets []vmTarget `json:"activeTargets"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(raw), &response); err != nil {
				problems = append(problems, fmt.Errorf("decode vmagent targets on pod %s: %w", pod.Name, err))
				continue
			}
			if response.Status != "success" {
				problems = append(problems, fmt.Errorf("vmagent targets API on pod %s did not report success", pod.Name))
				continue
			}
			if err := pools.validate(response.Data.ActiveTargets, started, time.Now()); err != nil {
				problems = append(problems, fmt.Errorf("vmagent pod %s: %w", pod.Name, err))
				continue
			}
			s.runtime.Logf("VMAgent pod %s scraped all %d expected pools", pod.Name, len(pools))
		}
		return len(problems) == 0, errors.Join(problems...)
	})
}
