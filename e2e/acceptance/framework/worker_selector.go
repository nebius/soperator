package framework

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"strings"

	"github.com/cucumber/godog"
)

type WorkerSelector struct {
	kubectl          *KubectlClient
	slurm            *SlurmClient
	slurmClusterName string
}

type WorkerSnapshot struct {
	Workers          []WorkerInfo
	CPUWorkers       []WorkerInfo
	GPUWorkers       []WorkerInfo
	NodeSets         []NodeSetInfo
	WorkersByNodeSet map[string][]WorkerInfo
}

type InsufficientWorkersError struct {
	Label string
	Found int
	Need  int
}

func NewWorkerSelector(kubectl *KubectlClient, slurm *SlurmClient, slurmClusterName string) *WorkerSelector {
	return &WorkerSelector{
		kubectl:          kubectl,
		slurm:            slurm,
		slurmClusterName: slurmClusterName,
	}
}

func (e *InsufficientWorkersError) Error() string {
	return fmt.Sprintf("found %d %s, need %d", e.Found, e.Label, e.Need)
}

func IsInsufficientWorkers(err error) bool {
	var target *InsufficientWorkersError
	return errors.As(err, &target)
}

func SkipIfInsufficientWorkers(logger Logger, err error) error {
	if err == nil {
		return nil
	}
	if !IsInsufficientWorkers(err) {
		return err
	}
	if logger != nil {
		logger.Logf("acceptance: %v, skipping scenario", err)
	}
	return godog.ErrSkip
}

func (s *WorkerSelector) Workers(ctx context.Context) ([]WorkerInfo, error) {
	names, err := s.slurm.MainPartitionNodeNames(ctx)
	if err != nil {
		return nil, err
	}

	nodes, err := s.slurm.NodeInfosWithRetries(ctx, names)
	if err != nil {
		return nil, err
	}
	workers := make([]WorkerInfo, 0, len(nodes))
	for _, node := range nodes {
		workers = append(workers, WorkerInfo{Name: node.Name, SlurmNode: node})
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i].Name < workers[j].Name })
	return workers, nil
}

func (s *WorkerSelector) Snapshot(ctx context.Context) (WorkerSnapshot, error) {
	nodeSets, err := s.kubectl.NodeSets(ctx, s.slurmClusterName)
	if err != nil {
		return WorkerSnapshot{}, err
	}
	if len(nodeSets) == 0 {
		return WorkerSnapshot{}, fmt.Errorf("no NodeSets found in namespace %s for Slurm cluster %q", SoperatorNamespace, s.slurmClusterName)
	}

	workers, err := s.Workers(ctx)
	if err != nil {
		return WorkerSnapshot{}, err
	}

	return newWorkerSnapshot(nodeSets, workers)
}

func newWorkerSnapshot(nodeSets []NodeSetInfo, workers []WorkerInfo) (WorkerSnapshot, error) {
	snapshot := WorkerSnapshot{
		NodeSets:         nodeSets,
		WorkersByNodeSet: make(map[string][]WorkerInfo, len(nodeSets)),
	}
	for _, nodeSet := range nodeSets {
		snapshot.WorkersByNodeSet[nodeSet.Name] = nil
	}
	if err := classifyWorkers(&snapshot, workers); err != nil {
		return WorkerSnapshot{}, err
	}
	return snapshot, nil
}

func (s *WorkerSelector) CPUWorkers(ctx context.Context) ([]WorkerInfo, error) {
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.CPUWorkers, nil
}

func (s *WorkerSelector) GPUWorkers(ctx context.Context) ([]WorkerInfo, error) {
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.GPUWorkers, nil
}

func (s *WorkerSelector) PickWorkers(ctx context.Context, count int) ([]WorkerInfo, error) {
	if workerReservationFromContext(ctx) != nil {
		return s.Acquire(ctx, WorkerRequirements{Count: count})
	}
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.PickWorkers(count)
}

func (s *WorkerSelector) PickCPUWorkers(ctx context.Context, count int) ([]WorkerInfo, error) {
	if workerReservationFromContext(ctx) != nil {
		return s.Acquire(ctx, WorkerRequirements{Kind: "CPU", Count: count})
	}
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.PickCPUWorkers(count)
}

func (s *WorkerSelector) PickGPUWorkers(ctx context.Context, count int) ([]WorkerInfo, error) {
	if workerReservationFromContext(ctx) != nil {
		return s.Acquire(ctx, WorkerRequirements{Kind: "GPU", Count: count})
	}
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.PickGPUWorkers(count)
}

func (s WorkerSnapshot) PickWorkers(count int) ([]WorkerInfo, error) {
	return PickWorkers(s.Workers, desiredWorkerCount(s.NodeSets), count, "workers", WorkerInfo.IsUsable)
}

// PickIdleWorkers picks workers that run no jobs, for allocations that need a whole worker right away.
func (s WorkerSnapshot) PickIdleWorkers(count int) ([]WorkerInfo, error) {
	return PickWorkers(s.Workers, desiredWorkerCount(s.NodeSets), count, "workers", WorkerInfo.IsIdle)
}

func (s WorkerSnapshot) PickCPUWorkers(count int) ([]WorkerInfo, error) {
	return PickWorkers(s.CPUWorkers, desiredCPUWorkerCount(s.NodeSets), count, "CPU workers", WorkerInfo.IsUsable)
}

func (s WorkerSnapshot) PickGPUWorkers(count int) ([]WorkerInfo, error) {
	return PickWorkers(s.GPUWorkers, desiredGPUWorkerCount(s.NodeSets), count, "GPU workers", WorkerInfo.IsUsable)
}

// PickWorkersByType selects CPU or GPU workers, accepting either type case-insensitively.
func (s WorkerSnapshot) PickWorkersByType(workerType string, count int) ([]WorkerInfo, error) {
	switch strings.ToUpper(workerType) {
	case "CPU":
		return s.PickCPUWorkers(count)
	case "GPU":
		return s.PickGPUWorkers(count)
	default:
		return nil, fmt.Errorf("unsupported worker type %q", workerType)
	}
}

// WithDocker returns a snapshot containing only Docker-enabled NodeSets and their workers.
func (s WorkerSnapshot) WithDocker() WorkerSnapshot {
	filtered := WorkerSnapshot{WorkersByNodeSet: make(map[string][]WorkerInfo)}
	for _, nodeSet := range s.NodeSets {
		if !nodeSet.DockerEnabled {
			continue
		}
		filtered.NodeSets = append(filtered.NodeSets, nodeSet)
		workers := s.WorkersByNodeSet[nodeSet.Name]
		filtered.WorkersByNodeSet[nodeSet.Name] = slices.Clone(workers)
		filtered.Workers = append(filtered.Workers, workers...)
		if nodeSet.HasGPU {
			filtered.GPUWorkers = append(filtered.GPUWorkers, workers...)
		} else {
			filtered.CPUWorkers = append(filtered.CPUWorkers, workers...)
		}
	}
	return filtered
}

func (s WorkerSnapshot) RequireAllWorkersUsable() error {
	return requireAllWorkersUsable(s.Workers, desiredWorkerCount(s.NodeSets), "workers")
}

func (s WorkerSnapshot) RequireGPUWorkersUsable() error {
	desired := desiredGPUWorkerCount(s.NodeSets)
	if desired == 0 && len(s.GPUWorkers) == 0 {
		return &InsufficientWorkersError{Label: "GPU workers", Found: 0, Need: 1}
	}
	return requireAllWorkersUsable(s.GPUWorkers, desired, "GPU workers")
}

func classifyWorkers(snapshot *WorkerSnapshot, workers []WorkerInfo) error {
	nodeSets := append([]NodeSetInfo(nil), snapshot.NodeSets...)
	sort.Slice(nodeSets, func(i, j int) bool {
		return len(nodeSets[i].Name) > len(nodeSets[j].Name)
	})

	var unmatched []string
	for _, worker := range workers {
		classified := worker
		matched := false
		for _, nodeSet := range nodeSets {
			prefix := nodeSet.Name + "-"
			if !strings.HasPrefix(worker.Name, prefix) {
				continue
			}
			classified.NodeSetName = nodeSet.Name
			classified.HasGPU = nodeSet.HasGPU
			classified.ManualPower = nodeSet.Ephemeral && !nodeSet.AutoResume
			snapshot.WorkersByNodeSet[nodeSet.Name] = append(snapshot.WorkersByNodeSet[nodeSet.Name], classified)
			if nodeSet.HasGPU {
				snapshot.GPUWorkers = append(snapshot.GPUWorkers, classified)
			} else {
				snapshot.CPUWorkers = append(snapshot.CPUWorkers, classified)
			}
			matched = true
			break
		}
		if !matched {
			unmatched = append(unmatched, worker.Name)
		}
		snapshot.Workers = append(snapshot.Workers, classified)
	}
	if len(unmatched) > 0 {
		sort.Strings(unmatched)
		known := make([]string, 0, len(snapshot.NodeSets))
		for _, nodeSet := range snapshot.NodeSets {
			known = append(known, nodeSet.Name)
		}
		sort.Strings(known)
		return fmt.Errorf("workers do not match any NodeSet: %s; known NodeSets: %s",
			strings.Join(unmatched, ", "), strings.Join(known, ", "))
	}
	return nil
}

// PickWorkers randomly selects workers accepted by matches, distinguishing
// unconfigured capacity from configured workers that are unavailable.
// configured counts every worker of the NodeSets; parked workers in pool are
// left out of it, as they are not capacity that a scenario can use. Powered-up
// workers are preferred, so a job does not wait for a power up needlessly.
func PickWorkers(pool []WorkerInfo, configured, count int, label string, matches func(WorkerInfo) bool) ([]WorkerInfo, error) {
	if count < 1 {
		return nil, fmt.Errorf("invalid %s count %d", label, count)
	}
	if available := AvailableCapacity(pool, configured); available < count {
		return nil, &InsufficientWorkersError{Label: label, Found: available, Need: count}
	}

	usable := matchingWorkers(pool, matches)
	if len(usable) < count {
		return nil, errors.New(WorkerAvailability(pool, configured, count, label, matches))
	}

	poweredUp := matchingWorkers(usable, func(worker WorkerInfo) bool { return worker.SlurmNode.IsReadyForImmediateWork() })
	poweredDown := matchingWorkers(usable, func(worker WorkerInfo) bool { return !worker.SlurmNode.IsReadyForImmediateWork() })
	out := make([]WorkerInfo, 0, count)
	for _, group := range [][]WorkerInfo{poweredUp, poweredDown} {
		for _, i := range rand.Perm(len(group)) {
			if len(out) == count {
				return out, nil
			}
			out = append(out, group[i])
		}
	}
	return out, nil
}

// AvailableCapacity is the number of configured workers that a scenario can use: parked workers in
// workers are left out.
func AvailableCapacity(workers []WorkerInfo, configured int) int {
	return max(0, configured-len(matchingWorkers(workers, WorkerInfo.IsParked)))
}

// requireAllWorkersUsable is strict: a parked worker is unavailable, because callers target every worker.
func requireAllWorkersUsable(pool []WorkerInfo, configured int, label string) error {
	if configured == len(pool) && len(matchingWorkers(pool, WorkerInfo.IsUsable)) == configured {
		return nil
	}
	return errors.New(WorkerAvailability(pool, configured, configured, label, WorkerInfo.IsUsable))
}

func matchingWorkers(workers []WorkerInfo, matches func(WorkerInfo) bool) []WorkerInfo {
	usable := make([]WorkerInfo, 0, len(workers))
	for _, worker := range workers {
		if matches(worker) {
			usable = append(usable, worker)
		}
	}
	return usable
}

func desiredWorkerCount(nodeSets []NodeSetInfo) int {
	var count int
	for _, nodeSet := range nodeSets {
		if nodeSet.Replicas > 0 {
			count += nodeSet.Replicas
		}
	}
	return count
}

func desiredCPUWorkerCount(nodeSets []NodeSetInfo) int {
	var count int
	for _, nodeSet := range nodeSets {
		if nodeSet.Replicas > 0 && !nodeSet.HasGPU {
			count += nodeSet.Replicas
		}
	}
	return count
}

func desiredGPUWorkerCount(nodeSets []NodeSetInfo) int {
	var count int
	for _, nodeSet := range nodeSets {
		if nodeSet.Replicas > 0 && nodeSet.HasGPU {
			count += nodeSet.Replicas
		}
	}
	return count
}

// WorkerAvailability describes matching workers and missing, unexpected, or
// unavailable workers. A positive need includes the requested count.
func WorkerAvailability(pool []WorkerInfo, configured, need int, label string, matches func(WorkerInfo) bool) string {
	usable := matchingWorkers(pool, matches)
	var problems, parked []string
	for _, worker := range pool {
		if matches(worker) {
			continue
		}
		if worker.IsParked() {
			parked = append(parked, worker.Name)
			continue
		}
		problems = append(problems, fmt.Sprintf("%s state=%s reason=%s",
			worker.Name, worker.SlurmNode.State, worker.SlurmNode.Reason))
	}
	if len(parked) > 0 {
		sort.Strings(parked)
		problems = append(problems, "powered down without auto resume: "+strings.Join(parked, ", "))
	}
	if missing := configured - len(pool); missing > 0 {
		problems = append(problems, fmt.Sprintf("%d configured %s missing from Slurm", missing, label))
	}
	if extra := len(pool) - configured; extra > 0 {
		problems = append(problems, fmt.Sprintf("%d unexpected %s present in Slurm", extra, label))
	}
	sort.Strings(problems)
	message := fmt.Sprintf("found %d usable %s", len(usable), label)
	if need > 0 {
		message += fmt.Sprintf(", need %d", need)
	}
	message += fmt.Sprintf(" (%d configured, %d discovered)", configured, len(pool))
	if len(problems) > 0 {
		message += ": " + strings.Join(problems, "; ")
	}
	return message
}
