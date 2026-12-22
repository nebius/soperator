package framework

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

// WorkerRequirements describes a complete allocation. Names restrict the
// candidate set; Count workers are chosen from it. Idle requires active, idle
// workers; otherwise healthy powered-down workers remain schedulable.
type WorkerRequirements struct {
	Kind    string
	Count   int
	NodeSet string
	Names   []string
	Docker  bool
	Idle    bool
	// SameNodeSet chooses a complete set from any eligible NodeSet on each retry.
	SameNodeSet bool
}

// Acquire waits for and reserves a complete allocation in an explicit ownership
// scope. Snapshot selectors remain read-only and do not establish ownership.
func (s *WorkerSelector) Acquire(ctx context.Context, needs WorkerRequirements) ([]WorkerInfo, error) {
	needs.Names = slices.Clone(needs.Names)
	return s.acquire(ctx, func(context.Context) ([]WorkerRequirements, error) {
		return []WorkerRequirements{needs}, nil
	}, false, nil)
}

// AcquireAny refreshes ordered alternatives on each retry and reserves the first
// complete available set. The optional eligible check runs only for an available
// set, before reservation creation; false rejects unsupported topology. Capture
// assertion baselines after acquisition, since these read-only checks can race.
func (s *WorkerSelector) AcquireAny(
	ctx context.Context,
	alternatives func(context.Context) ([]WorkerRequirements, error),
	eligible func(context.Context, WorkerRequirements) (bool, error),
) ([]WorkerInfo, error) {
	return s.acquire(ctx, alternatives, false, eligible)
}

// AcquireAllPoweredUp reserves every powered-up worker of kind before health
// observations. It refreshes the footprint while waiting for busy or leased
// workers, and fails on unhealthy workers without another reservation owner.
func (s *WorkerSelector) AcquireAllPoweredUp(ctx context.Context, kind string) ([]WorkerInfo, error) {
	return s.acquire(ctx, func(context.Context) ([]WorkerRequirements, error) {
		return []WorkerRequirements{{Kind: kind, Idle: true}}, nil
	}, true, nil)
}

func (s *WorkerSelector) acquire(
	ctx context.Context,
	alternatives func(context.Context) ([]WorkerRequirements, error),
	allPoweredUp bool,
	eligible func(context.Context, WorkerRequirements) (bool, error),
) ([]WorkerInfo, error) {
	reservation := workerReservationFromContext(ctx)
	if reservation == nil {
		return nil, fmt.Errorf("reserve workers: an ownership scope is required")
	}
	var selected WorkerRequirements
	backend := &slurmReservations{runtime: s.slurm.runtime, hosts: &reservation.manager.hosts}
	workers, err := reservation.acquire(ctx, backend, func(waitCtx context.Context) (workerDiscovery, error) {
		choices, err := alternatives(waitCtx)
		if err != nil {
			return workerDiscovery{}, err
		}
		for _, needs := range choices {
			if err := validateWorkerRequirements(needs, allPoweredUp); err != nil {
				return workerDiscovery{}, err
			}
		}
		var pending *workerDiscovery
		var insufficient error = &InsufficientWorkersError{Label: "eligible complete worker sets", Found: 0, Need: 1}
		for _, needs := range choices {
			observation, err := s.reservationCandidates(waitCtx, needs, allPoweredUp)
			if IsInsufficientWorkers(err) {
				insufficient = err
				continue
			}
			if err != nil {
				return workerDiscovery{}, err
			}
			var usable int
			for _, candidate := range observation.candidates {
				if candidate.usable() {
					usable++
				}
			}
			if usable < observation.count {
				if pending == nil {
					pending = &observation
				}
				continue
			}
			if eligible != nil {
				ok, err := eligible(waitCtx, needs)
				if err != nil {
					return workerDiscovery{}, err
				}
				if !ok {
					continue
				}
			}
			selected = needs
			return observation, nil
		}
		if pending != nil {
			return *pending, nil
		}
		return workerDiscovery{}, insufficient
	}, func(verifyCtx context.Context, workers []WorkerInfo) ([]WorkerInfo, error) {
		nodes, err := s.slurm.NodeInfosNoRetries(verifyCtx, WorkerNames(workers))
		if err != nil {
			return nil, err
		}
		if err := recoveredWorkers(verifyCtx, s.slurm.runtime, nodes, workers, selected.Idle); err != nil {
			return nil, err
		}
		for i := range workers {
			workers[i].SlurmNode = nodes[i]
		}
		return workers, nil
	})
	if err == nil {
		s.slurm.runtime.Logf("Reserved workers %v for %s", WorkerNames(workers), reservation.name)
	}
	return workers, err
}

func validateWorkerRequirements(needs WorkerRequirements, allPoweredUp bool) error {
	if needs.Count < 1 && !allPoweredUp {
		return fmt.Errorf("reserve workers: invalid count %d", needs.Count)
	}
	if kind := strings.ToUpper(needs.Kind); kind != "" && kind != "CPU" && kind != "GPU" {
		return fmt.Errorf("reserve workers: unsupported type %q", needs.Kind)
	}
	seen := make(map[string]bool, len(needs.Names))
	for _, name := range needs.Names {
		if !IsSlurmNodeName(name) || seen[name] {
			return fmt.Errorf("reserve workers: invalid or duplicate name %q", name)
		}
		seen[name] = true
	}
	if len(needs.Names) != 0 && len(needs.Names) < needs.Count {
		return fmt.Errorf("reserve workers: %d names cannot satisfy count %d", len(needs.Names), needs.Count)
	}
	return nil
}

// Reserve acquires every named worker for a custom selection. Record baselines
// only after it succeeds, using freshly queried state.
func (s *WorkerSelector) Reserve(ctx context.Context, needs WorkerRequirements) error {
	if len(needs.Names) == 0 || len(needs.Names) != needs.Count {
		return fmt.Errorf("reserve selected workers: names must describe the complete allocation")
	}
	_, err := s.Acquire(ctx, needs)
	return err
}

func (s *WorkerSelector) reservationCandidates(ctx context.Context, needs WorkerRequirements, allPoweredUp bool) (workerDiscovery, error) {
	r := workerReservationFromContext(ctx)
	observed, err := r.manager.discovery.get(ctx, s.slurmClusterName, reservationPollInterval, func(readCtx context.Context) (reservationDiscovery, error) {
		// Snapshot and readiness apply to all requests. Filter only after sharing the read.
		reader := *s
		kubectl := *s.kubectl
		kubectl.retryTransientOnly = true
		reader.kubectl = &kubectl
		snapshot, err := reader.Snapshot(readCtx)
		if err != nil {
			return reservationDiscovery{}, err
		}
		pods, err := kubectl.WorkerPods(readCtx)
		if err != nil {
			return reservationDiscovery{}, err
		}
		ready, err := workerReadiness(readCtx, &kubectl, pods)
		if err != nil {
			return reservationDiscovery{}, err
		}
		reservations, err := r.backend.list(readCtx)
		if err != nil {
			return reservationDiscovery{}, err
		}
		occupied := make(map[string]string)
		for _, lease := range reservations {
			for _, name := range lease.Nodes {
				occupied[name] = lease.Name
			}
		}
		return reservationDiscovery{snapshot: snapshot, ready: ready, occupied: occupied}, nil
	})
	if err != nil {
		return workerDiscovery{}, err
	}
	snapshot := observed.snapshot
	if needs.Docker {
		snapshot = snapshot.WithDocker()
	}
	// Parked workers are not capacity for a general allocation; a named allocation may still take them.
	skipParked := !allPoweredUp && len(needs.Names) == 0
	parked := make(map[string]int)
	if skipParked {
		for _, worker := range snapshot.Workers {
			if worker.IsParked() {
				parked[worker.NodeSetName]++
			}
		}
	}
	var configured, replicas int
	for _, nodeSet := range snapshot.NodeSets {
		if needs.NodeSet != "" && nodeSet.Name != needs.NodeSet ||
			strings.EqualFold(needs.Kind, "CPU") && nodeSet.HasGPU ||
			strings.EqualFold(needs.Kind, "GPU") && !nodeSet.HasGPU {
			continue
		}
		available := max(0, nodeSet.Replicas-parked[nodeSet.Name])
		if needs.SameNodeSet {
			configured = max(configured, available)
			replicas = max(replicas, nodeSet.Replicas)
		} else {
			configured += available
			replicas += max(0, nodeSet.Replicas)
		}
	}
	if configured < max(1, needs.Count) {
		label := "matching workers"
		if needs.SameNodeSet {
			label += " in one NodeSet"
		}
		return workerDiscovery{}, &InsufficientWorkersError{Label: label, Found: configured, Need: max(1, needs.Count)}
	}
	if len(needs.Names) != 0 {
		configured = min(configured, len(needs.Names))
		replicas = min(replicas, len(needs.Names))
	}
	ready := observed.ready
	var candidates []workerCandidate
	var discovered int
	for _, worker := range snapshot.Workers {
		if needs.NodeSet != "" && worker.NodeSetName != needs.NodeSet ||
			strings.EqualFold(needs.Kind, "CPU") && worker.HasGPU ||
			strings.EqualFold(needs.Kind, "GPU") && !worker.HasGPU ||
			len(needs.Names) != 0 && !slices.Contains(needs.Names, worker.Name) {
			continue
		}
		discovered++
		if allPoweredUp {
			if slices.ContainsFunc(inactiveSlurmNodeStateFlags, worker.SlurmNode.HasStateFlag) {
				continue
			}
			if !worker.SlurmNode.IsHealthy() && observed.occupied[worker.Name] == "" {
				return workerDiscovery{}, fmt.Errorf("observe powered-up worker %s: state=%s reason=%s", worker.Name, worker.SlurmNode.State, worker.SlurmNode.Reason)
			}
		}
		candidate := workerCandidate{worker: worker}
		if lease := observed.occupied[worker.Name]; lease != "" {
			candidate.reason = "worker belongs to native reservation " + lease
		}
		if worker.SlurmNode.IsReadyForImmediateWork() && !ready[worker.Name] {
			candidate.reason = "worker pod or Kubernetes host is not Ready"
		}
		if needs.Idle && (!worker.IsIdle() || worker.SlurmNode.HasStateFlag("COMPLETING")) {
			candidate.reason = "worker is not active and idle"
		}
		if skipParked && worker.IsParked() {
			candidate.reason = "worker is powered down without auto resume"
		}
		candidates = append(candidates, candidate)
	}
	// Powered-up workers first, so a job does not wait for a power up needlessly.
	slices.SortStableFunc(candidates, func(a, b workerCandidate) int {
		return cmp.Compare(powerUpRank(a.worker), powerUpRank(b.worker))
	})
	count := needs.Count
	if allPoweredUp {
		if discovered != configured {
			return workerDiscovery{}, fmt.Errorf("find all matching workers: found %d, configured %d", discovered, configured)
		}
		count = len(candidates)
		if count == 0 {
			return workerDiscovery{}, &InsufficientWorkersError{Label: "powered-up workers", Found: 0, Need: 1}
		}
	}
	if needs.SameNodeSet {
		candidates = candidatesInOneNodeSet(candidates, snapshot.NodeSets, count)
	}
	return workerDiscovery{candidates: candidates, configured: configured, replicas: replicas, count: count}, nil
}

func powerUpRank(worker WorkerInfo) int {
	if worker.SlurmNode.IsReadyForImmediateWork() {
		return 0
	}
	return 1
}

func candidatesInOneNodeSet(candidates []workerCandidate, nodeSets []NodeSetInfo, count int) []workerCandidate {
	var selected []workerCandidate
	mostUsable := -1
	for _, nodeSet := range nodeSets {
		if nodeSet.Replicas < count {
			continue
		}
		var group []workerCandidate
		var usable int
		for _, candidate := range candidates {
			if candidate.worker.NodeSetName == nodeSet.Name {
				group = append(group, candidate)
				if candidate.usable() {
					usable++
				}
			}
		}
		if len(group) > 0 && usable > mostUsable {
			selected, mostUsable = group, usable
		}
		if usable >= count {
			break
		}
	}
	return selected
}

func workerReadiness(ctx context.Context, kubectl *KubectlClient, pods []WorkerPodInfo) (map[string]bool, error) {
	var hosts []string
	for _, pod := range pods {
		if pod.KubernetesNodeName != "" && !slices.Contains(hosts, pod.KubernetesNodeName) {
			hosts = append(hosts, pod.KubernetesNodeName)
		}
	}
	ready := make(map[string]bool, len(pods))
	if len(hosts) == 0 {
		return ready, nil
	}
	slices.Sort(hosts)
	args := append([]string{"get", "nodes"}, hosts...)
	args = append(args, "--ignore-not-found", "-o", "json")
	// kubectl emits a Node for one named host and a List for multiple hosts.
	var response struct {
		corev1.Node
		Items []corev1.Node `json:"items"`
	}
	output, err := kubectl.read(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("read worker Kubernetes hosts: %w", err)
	}
	if strings.TrimSpace(output) == "" {
		return ready, nil
	}
	if err := json.Unmarshal([]byte(output), &response); err != nil {
		return nil, fmt.Errorf("decode worker Kubernetes hosts: %w", err)
	}
	if response.Name != "" {
		response.Items = append(response.Items, response.Node)
	}
	hostReady := make(map[string]bool, len(response.Items))
	for _, node := range response.Items {
		hostReady[node.Name] = node.DeletionTimestamp == nil && !node.Spec.Unschedulable && kubeobjects.NodeReady(node)
	}
	for _, pod := range pods {
		ready[pod.SlurmNodeName] = pod.Ready && hostReady[pod.KubernetesNodeName]
	}
	return ready, nil
}
