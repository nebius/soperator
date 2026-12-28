package framework

type WorkerInfo struct {
	Name        string
	NodeSetName string
	HasGPU      bool
	// ManualPower marks a worker of an ephemeral NodeSet with AutoResume off: Slurm never powers it up for a job.
	ManualPower bool
	SlurmNode   SlurmNodeInfo
}

// IsUsable reports a worker that can run a job. A healthy powered-down worker is usable only when
// Slurm can power it up for the job.
func (w WorkerInfo) IsUsable() bool {
	return w.SlurmNode.IsUsable() && !w.IsParked()
}

// IsParked reports a healthy worker that an administrator powered down on purpose and that Slurm does not
// power up for jobs. It is unavailable capacity rather than a degraded worker.
func (w WorkerInfo) IsParked() bool {
	return w.ManualPower && w.SlurmNode.IsHealthy() && w.SlurmNode.IsPoweringDownOrPoweredDown()
}

func (w WorkerInfo) IsIdle() bool {
	return w.SlurmNode.IsIdle()
}

// ClusterInfo holds static runner metadata. It intentionally contains no
// discovered cluster topology; steps should query live state at scenario time.
type ClusterInfo struct {
	SlurmClusterName       string
	TargetSoperatorVersion string
	ExpectedUbuntuVersion  string
	ExpectedCUDAVersion    string
}

func WorkerNames(workers []WorkerInfo) []string {
	names := make([]string, 0, len(workers))
	for _, worker := range workers {
		names = append(names, worker.Name)
	}
	return names
}
