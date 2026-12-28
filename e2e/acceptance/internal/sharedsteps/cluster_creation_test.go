package sharedsteps

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func TestNodeLocalJailSubmountPermissionsCommand(t *testing.T) {
	command := nodeLocalJailSubmountPermissionsCommand([]string{"/mnt/local-data"})

	assert.Contains(t, command, "for path in '/mnt/local-data'")
	assert.Contains(t, command, `stat -c '%a'`)
	assert.Contains(t, command, `[ "$mode" != "777" ]`)
}

func TestNodeLocalJailSubmountPaths(t *testing.T) {
	mounts := []framework.JailSubMountInfo{
		{Name: "home", MountPath: "/home"},
		{Name: "image-storage", MountPath: "/mnt/image-storage", UsesVolumeClaimTemplate: true},
		{Name: "local-data", MountPath: "/mnt/local-data"},
		{Name: "local-nvme", MountPath: "/mnt/local-nvme"},
		{Name: "scratch", MountPath: "/scratch", UsesVolumeClaimTemplate: true},
	}

	paths, err := nodeLocalJailSubmountPaths(mounts, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"/mnt/local-data", "/scratch"}, paths)

	paths, err = nodeLocalJailSubmountPaths(mounts, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"/mnt/local-data", "/mnt/local-nvme", "/scratch"}, paths)
}

func TestNodeLocalJailSubmountPathsAllowsNoNodeLocalStorage(t *testing.T) {
	paths, err := nodeLocalJailSubmountPaths([]framework.JailSubMountInfo{
		{Name: "home", MountPath: "/home"},
		{Name: "image-storage", MountPath: "/mnt/image-storage", ReadOnly: true, UsesVolumeClaimTemplate: true},
	}, false)
	require.NoError(t, err)
	assert.Empty(t, paths)
}

func TestNodeLocalJailSubmountPathsRejectsReadOnlyVolumeClaimTemplate(t *testing.T) {
	_, err := nodeLocalJailSubmountPaths([]framework.JailSubMountInfo{{
		Name:                    "scratch",
		MountPath:               "/scratch",
		ReadOnly:                true,
		UsesVolumeClaimTemplate: true,
	}}, false)
	assert.ErrorContains(t, err, "node-local mount scratch at /scratch is read-only")
}

func TestNodeLocalJailSubmountPathsRejectsInvalidVolumeClaimTemplatePath(t *testing.T) {
	_, err := nodeLocalJailSubmountPaths([]framework.JailSubMountInfo{{
		Name:                    "scratch",
		MountPath:               "/scratch/../data",
		UsesVolumeClaimTemplate: true,
	}}, false)
	assert.ErrorContains(t, err, "parent traversal is not allowed")
}

func TestNodeLocalJailSubmountPathsRequiresConfiguredLocalNVMe(t *testing.T) {
	_, err := nodeLocalJailSubmountPaths(nil, true)
	assert.ErrorContains(t, err, "no local-nvme jail submount")
}

func TestValidateSlurmNodeHealthOutputAllowsHealthyPoweredDownNodes(t *testing.T) {
	output := "NodeName=worker-0 State=IDLE+CLOUD+POWERED_DOWN\nNodeName=worker-1 State=IDLE+POWERING_UP"
	require.NoError(t, validateSlurmNodeHealthOutput(output))
}

func TestValidateSlurmNodeHealthOutputRejectsExactUnhealthyFlags(t *testing.T) {
	err := validateSlurmNodeHealthOutput("NodeName=worker-0 State=IDLE+DRAIN\nNodeName=worker-1 State=DOWN")
	require.Error(t, err)
	assert.ErrorContains(t, err, "worker-0 state=IDLE+DRAIN")
	assert.ErrorContains(t, err, "worker-1 state=DOWN")
}

func TestValidateSlurmNodeHealthOutputRejectsMissingState(t *testing.T) {
	err := validateSlurmNodeHealthOutput("NodeName=worker-0 CPUs=16")
	require.Error(t, err)
	assert.ErrorContains(t, err, "State is missing")
}

func TestJailUbuntuRelease(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		wantError    string
	}{
		{name: "Ubuntu 26.04", output: "ID=ubuntu\nVERSION_ID=\"26.04\"\n"},
		{name: "Ubuntu fallback", output: "ID=ubuntu\nVERSION_ID=24.04", wantError: `VERSION_ID="24.04"`},
		{name: "another distribution", output: "ID=debian\nVERSION_ID=26.04", wantError: `ID="debian"`},
		{name: "missing release", output: "ID=ubuntu", wantError: `VERSION_ID=""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateUbuntuRelease(tc.output, "26.04")
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
		})
	}
}

func TestValidatePopulateJailCUDAImage(t *testing.T) {
	require.NoError(t, validatePopulateJailCUDAImage(
		"cr.nebius.cloud/soperator/populate_jail:6.0.0-slurm26.05.6-nebius-1-build2-cuda13.4.3",
		"13.4.3",
	))
	require.ErrorContains(t, validatePopulateJailCUDAImage(
		"cr.nebius.cloud/soperator/populate_jail:6.0.0-slurm26.05.6-nebius-1-cuda13.5.0",
		"13.4.3",
	), "expected populateJail image with CUDA 13.4.3")
}

func TestValidateCUDACompilerVersion(t *testing.T) {
	output := "nvcc: NVIDIA (R) Cuda compiler driver\nCuda compilation tools, release 13.4, V13.4.88\n"
	require.NoError(t, validateCUDACompilerVersion(output, "13.4.3"))
	require.ErrorContains(t, validateCUDACompilerVersion(output, "13.5.0"), "nvcc reports 13.4")
	require.ErrorContains(t, validateCUDACompilerVersion("unexpected", "13.4.3"), "parse CUDA release")
}

func TestCheckNodeSetsReadyCountsActiveWorkersOfEphemeralNodeSets(t *testing.T) {
	const nodeSets = `{"items":[
		{"metadata":{"name":"worker","namespace":"soperator"},"spec":{"clusterName":"soperator","replicas":1},"status":{"phase":"Ready","replicas":1}},
		{"metadata":{"name":"worker-auto","namespace":"soperator"},"spec":{"clusterName":"soperator","replicas":2,"ephemeralNodes":true},"status":{"phase":"Ready","replicas":0}},
		{"metadata":{"name":"worker-manual","namespace":"soperator"},"spec":{"clusterName":"soperator","replicas":2,"ephemeralNodes":true},"status":{"phase":"Ready","replicas":%d}}
	]}`
	powerState := func(name, active string) (string, string) {
		return "get\x00nodesetpowerstate\x00" + name + "\x00-n\x00soperator\x00-o\x00json", `{"spec":{"activeNodes":` + active + `}}`
	}
	for _, tc := range []struct {
		name          string
		manualRunning int
		wantErr       string
	}{
		{name: "powered-down workers are not missing", manualRunning: 1},
		{name: "an active worker is missing", manualRunning: 0, wantErr: "soperator/worker-manual phase=Ready ready=0/1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outputs := map[string]string{"get\x00nodesets\x00-n\x00soperator\x00-o\x00json": fmt.Sprintf(nodeSets, tc.manualRunning)}
			for name, active := range map[string]string{"worker-auto": "[]", "worker-manual": "[0]"} {
				key, value := powerState(name, active)
				outputs[key] = value
			}
			s := &ClusterCreation{info: &framework.ClusterInfo{SlurmClusterName: "soperator"}, kubectl: framework.NewKubectlClient(&nodeSetHelperExec{outputs: outputs})}
			err := s.checkNodeSetsReady(t.Context())
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.wantErr)
		})
	}
}

func TestNodeSetSmokeWorkerPrefersPoweredUpWorkers(t *testing.T) {
	poweredUp := framework.WorkerInfo{Name: "worker-manual-1", ManualPower: true, SlurmNode: framework.SlurmNodeInfo{State: "IDLE+CLOUD"}}
	parked := framework.WorkerInfo{Name: "worker-manual-0", ManualPower: true, SlurmNode: framework.SlurmNodeInfo{State: "IDLE+CLOUD+POWERED_DOWN"}}
	resumable := framework.WorkerInfo{Name: "worker-auto-0", SlurmNode: framework.SlurmNodeInfo{State: "IDLE+CLOUD+POWERED_DOWN"}}
	for _, tc := range []struct {
		name    string
		workers []framework.WorkerInfo
		want    string
	}{
		{name: "powered-up worker after a parked one", workers: []framework.WorkerInfo{parked, poweredUp}, want: "worker-manual-1"},
		{name: "a worker that Slurm can power up", workers: []framework.WorkerInfo{resumable}, want: "worker-auto-0"},
		{name: "only parked workers", workers: []framework.WorkerInfo{parked}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker, ok := nodeSetSmokeWorker(tc.workers)
			assert.Equal(t, tc.want != "", ok)
			assert.Equal(t, tc.want, worker.Name)
		})
	}
}
