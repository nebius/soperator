package exporter

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"nebius.ai/slurm-operator/internal/slurmapi"
	"nebius.ai/slurm-operator/internal/slurmapi/fake"
)

func newTestMetricsCollector(slurmAPIClient slurmapi.Client) *MetricsCollector {
	return NewMetricsCollector(slurmAPIClient, slurmapi.ListJobsParams{})
}

func collectOnce(ctx context.Context, collector *MetricsCollector) error {
	return errors.Join(
		collector.refreshNodes(ctx, 0),
		collector.refreshJobs(ctx, 0),
		collector.refreshDiag(ctx, 0),
	)
}

func testNode(name string) slurmapi.Node {
	return slurmapi.Node{
		Name:       name,
		InstanceID: name + "-instance",
		States:     map[api.V0044NodeState]struct{}{api.V0044NodeStateIDLE: {}},
		Tres:       "cpu=4,mem=8000M,gres/gpu=1",
		Address:    "10.0.0.1",
	}
}

func TestMetricsCollector_RefreshJobsDropsStaleSequence(t *testing.T) {
	mockClient := &fake.MockClient{}
	collector := newTestMetricsCollector(mockClient)

	mockClient.EXPECT().ListJobsWithParams(mock.Anything, mock.Anything).
		Return([]slurmapi.Job{{ID: 2, State: "RUNNING"}}, nil).Once()
	mockClient.EXPECT().ListJobsWithParams(mock.Anything, mock.Anything).
		Return([]slurmapi.Job{{ID: 1, State: "PENDING"}}, nil).Once()

	require.NoError(t, collector.refreshJobs(context.Background(), 2))
	require.NoError(t, collector.refreshJobs(context.Background(), 1))

	state := collector.state.Load()
	require.Len(t, state.jobs, 1)
	assert.Equal(t, int32(2), state.jobs[0].ID)
}

func TestMetricsCollector_RefreshNodesDropsStaleSequence(t *testing.T) {
	mockClient := &fake.MockClient{}
	collector := newTestMetricsCollector(mockClient)

	mockClient.EXPECT().ListNodes(mock.Anything).
		Return([]slurmapi.Node{testNode("node-2")}, nil).Once()
	mockClient.EXPECT().ListNodes(mock.Anything).
		Return([]slurmapi.Node{testNode("node-1")}, nil).Once()

	require.NoError(t, collector.refreshNodes(context.Background(), 2))
	require.NoError(t, collector.refreshNodes(context.Background(), 1))

	state := collector.state.Load()
	require.Len(t, state.nodes, 1)
	assert.Equal(t, "node-2", state.nodes[0].Name)
}

func TestMetricsCollector_RefreshDiagDropsStaleSequence(t *testing.T) {
	mockClient := &fake.MockClient{}
	collector := newTestMetricsCollector(mockClient)
	serverThreadCount2 := int32(2)
	serverThreadCount1 := int32(1)

	mockClient.EXPECT().GetDiag(mock.Anything).
		Return(&slurmapi.Diag{Statistics: slurmapi.Statistics{ServerThreadCount: &serverThreadCount2}}, nil).Once()
	mockClient.EXPECT().GetDiag(mock.Anything).
		Return(&slurmapi.Diag{Statistics: slurmapi.Statistics{ServerThreadCount: &serverThreadCount1}}, nil).Once()

	require.NoError(t, collector.refreshDiag(context.Background(), 2))
	require.NoError(t, collector.refreshDiag(context.Background(), 1))

	state := collector.state.Load()
	require.NotNil(t, state.diag)
	require.NotNil(t, state.diag.Statistics.ServerThreadCount)
	assert.Equal(t, int32(2), *state.diag.Statistics.ServerThreadCount)
}

func TestMetricsCollector_PreservesLastSuccessfulJobsOnRefreshFailure(t *testing.T) {
	mockClient := &fake.MockClient{}
	collector := newTestMetricsCollector(mockClient)
	registry := prometheus.NewRegistry()
	require.NoError(t, collector.Monitoring.Register(registry))

	mockClient.EXPECT().ListNodes(mock.Anything).Return([]slurmapi.Node{}, nil).Once()
	mockClient.EXPECT().ListJobsWithParams(mock.Anything, mock.Anything).
		Return([]slurmapi.Job{{ID: 123, Name: "last-good-job", State: "RUNNING"}}, nil).Once()
	mockClient.EXPECT().GetDiag(mock.Anything).Return(nil, nil).Once()
	require.NoError(t, collectOnce(context.Background(), collector))

	mockClient.EXPECT().ListJobsWithParams(mock.Anything, mock.Anything).Return(nil, assert.AnError).Once()
	require.Error(t, collector.refreshJobs(context.Background(), 0))

	state := collector.state.Load()
	require.Len(t, state.jobs, 1)
	assert.Equal(t, int32(123), state.jobs[0].ID)

	ch := make(chan prometheus.Metric, 20)
	go func() {
		collector.Collect(ch)
		close(ch)
	}()

	var metricsText []string
	for metric := range ch {
		metricsText = append(metricsText, toPrometheusLikeString(t, metric))
	}
	assert.Contains(t, strings.Join(metricsText, "\n"), `job_id="123"`)

	families, err := registry.Gather()
	require.NoError(t, err)
	assert.Equal(t, float64(1), collectorErrorValue(families, "jobs"))
}

// Helper function to setup mocks and collect state for tests
func setupCollectorWithMockedData(t *testing.T, collector *MetricsCollector, mockClient *fake.MockClient, nodes []slurmapi.Node, jobs []slurmapi.Job, diag *slurmapi.Diag) {
	mockClient.EXPECT().ListNodes(mock.Anything).Return(nodes, nil).Once()
	mockClient.EXPECT().ListJobsWithParams(mock.Anything, mock.Anything).Return(jobs, nil).Once()
	mockClient.EXPECT().GetDiag(mock.Anything).Return(diag, nil).Once()

	ctx := context.Background()

	// Preserve the initial lastGPUSecondsUpdate for accurate GPU seconds calculations in tests
	initialState := collector.state.Load()
	if initialState == nil {
		initialState = newMetricsCollectorState()
	}
	preservedTime := initialState.lastGPUSecondsUpdate

	require.NoError(t, collectOnce(ctx, collector))

	// Restore the preserved time for GPU seconds calculations
	currentState := collector.state.Load()
	currentState.lastGPUSecondsUpdate = preservedTime
	collector.state.Store(currentState)
}

func nextNodesSequence(collector *MetricsCollector) uint64 {
	return collector.state.Load().nodesCollectionSequence + 1
}

func nextJobsSequence(collector *MetricsCollector) uint64 {
	return collector.state.Load().jobsCollectionSequence + 1
}

func nextDiagSequence(collector *MetricsCollector) uint64 {
	return collector.state.Load().diagCollectionSequence + 1
}

func collectorErrorValue(families []*dto.MetricFamily, collector string) float64 {
	for _, mf := range families {
		if mf.GetName() != "slurm_exporter_collector_errors_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "collector" && lp.GetValue() == collector {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func TestMetricsCollector_Describe(t *testing.T) {
	mockClient := &fake.MockClient{}
	collector := newTestMetricsCollector(mockClient)

	ch := make(chan *prometheus.Desc, 10)
	go func() {
		collector.Describe(ch)
		close(ch)
	}()

	var descriptors []*prometheus.Desc
	for desc := range ch {
		descriptors = append(descriptors, desc)
	}

	// Should have base descriptors plus RPC metrics: nodeInfo, jobInfo, jobNode, jobDuration + 4 RPC metrics + 1 controller metric
	assert.GreaterOrEqual(t, len(descriptors), 9)

	// Verify descriptor names
	found := make(map[string]bool)
	for _, desc := range descriptors {
		found[desc.String()] = true
	}

	// Base metrics
	assert.Contains(t, found, `Desc{fqName: "slurm_node_info", help: "Slurm node info", unit: "", constLabels: {}, variableLabels: {node_name,instance_id,nodeset_name,state_base,state_is_drain,state_is_maintenance,state_is_reserved,state_is_completing,state_is_fail,state_is_planned,state_is_not_responding,state_is_invalid,state_is_cloud,state_is_power_down,state_is_power_drain,state_is_powered_down,state_is_powering_down,state_is_powering_up,state_is_power_up,state_is_reboot_requested,state_is_reboot_issued,is_unavailable,reservation_name,address,reason,comment}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_cpus_total", help: "Total CPUs on the node", unit: "", constLabels: {}, variableLabels: {node_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_cpus_allocated", help: "CPUs allocated on the node", unit: "", constLabels: {}, variableLabels: {node_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_cpus_idle", help: "Idle CPUs on the node", unit: "", constLabels: {}, variableLabels: {node_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_cpus_effective", help: "Effective CPUs on the node", unit: "", constLabels: {}, variableLabels: {node_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_memory_total_bytes", help: "Total memory on the node in bytes", unit: "", constLabels: {}, variableLabels: {node_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_memory_allocated_bytes", help: "Allocated memory on the node in bytes", unit: "", constLabels: {}, variableLabels: {node_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_memory_free_bytes", help: "Free memory on the node in bytes", unit: "", constLabels: {}, variableLabels: {node_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_memory_effective_bytes", help: "Effective memory on the node in bytes", unit: "", constLabels: {}, variableLabels: {node_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_partition", help: "Slurm node partition mapping", unit: "", constLabels: {}, variableLabels: {node_name,partition}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_nvlink_instance_group", help: "Mapping between Slurm nodes and NVLink instance groups", unit: "", constLabels: {}, variableLabels: {node_name,instance_id,nvlink_instance_group,nodeset_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_job_info", help: "Slurm job detail information", unit: "", constLabels: {}, variableLabels: {job_id,job_state,job_state_reason,slurm_partition,job_name,user_name,user_mail,user_id,standard_error,standard_output,array_job_id,array_task_id,submit_time,start_time,end_time,finished_time}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_node_job", help: "Slurm job node information", unit: "", constLabels: {}, variableLabels: {job_id,node_name,nvlink_instance_group,nodeset_name}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_job_duration_seconds", help: "Slurm job duration in seconds", unit: "", constLabels: {}, variableLabels: {job_id}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_job_cpus", help: "CPUs allocated to a Slurm job", unit: "", constLabels: {}, variableLabels: {job_id}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_job_memory_bytes", help: "Memory allocated to a Slurm job in bytes", unit: "", constLabels: {}, variableLabels: {job_id}}`)

	// RPC metrics
	assert.Contains(t, found, `Desc{fqName: "slurm_controller_rpc_calls_total", help: "Total count of RPC calls by message type", unit: "", constLabels: {}, variableLabels: {message_type}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_controller_rpc_duration_seconds_total", help: "Total time spent processing RPCs by message type", unit: "", constLabels: {}, variableLabels: {message_type}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_controller_rpc_user_calls_total", help: "Total count of RPC calls by user", unit: "", constLabels: {}, variableLabels: {user,user_id}}`)
	assert.Contains(t, found, `Desc{fqName: "slurm_controller_rpc_user_duration_seconds_total", help: "Total time spent on user RPCs", unit: "", constLabels: {}, variableLabels: {user,user_id}}`)

	// Controller metrics
	assert.Contains(t, found, `Desc{fqName: "slurm_controller_server_thread_count", help: "Number of server threads", unit: "", constLabels: {}, variableLabels: {}}`)
}

func TestMetricsCollector_NodeTopologyMetrics(t *testing.T) {
	mockClient := &fake.MockClient{}
	source := nodeTopologySourceFunc(func(context.Context) (map[string]NodeTopology, error) {
		return map[string]NodeTopology{
			"worker-0": {
				KubernetesNode:      "k8s-node-1",
				NVLinkInstanceGroup: "nvlig-1",
				SlurmNodeSetName:    "gpu-workers",
			},
		}, nil
	})
	collector := newMetricsCollector(mockClient, slurmapi.ListJobsParams{}, source)

	mockClient.EXPECT().ListNodes(mock.Anything).Return([]slurmapi.Node{
		testNode("worker-0"),
		testNode("worker-without-topology"),
	}, nil).Once()
	mockClient.EXPECT().ListJobsWithParams(mock.Anything, mock.Anything).Return([]slurmapi.Job{
		{ID: 123, State: "RUNNING", Nodes: "worker-0"},
	}, nil).Once()
	mockClient.EXPECT().GetDiag(mock.Anything).Return(nil, nil).Once()

	require.NoError(t, collectOnce(context.Background(), collector))
	require.NoError(t, collector.refreshNodeTopologies(context.Background(), 1))

	ch := make(chan prometheus.Metric, 50)
	go func() {
		collector.Collect(ch)
		close(ch)
	}()

	var metricsText []string
	for metric := range ch {
		metricsText = append(metricsText, toPrometheusLikeString(t, metric))
	}

	assert.Contains(t, metricsText, `GAUGE; slurm_node_nvlink_instance_group{instance_id="worker-0-instance",node_name="worker-0",nodeset_name="gpu-workers",nvlink_instance_group="nvlig-1"} 1`)
	assert.Contains(t, metricsText, `GAUGE; slurm_node_job{job_id="123",node_name="worker-0",nodeset_name="gpu-workers",nvlink_instance_group="nvlig-1"} 1`)
	assertMetricHasLabels(t, metricsText, []string{`node_name="worker-0"`, `nodeset_name="gpu-workers"`})
	assertMetricHasLabels(t, metricsText, []string{`node_name="worker-without-topology"`, `nodeset_name=""`})
}

func TestMetricsCollector_NodeTopologyRefreshRetriesAfterTimeout(t *testing.T) {
	calls := 0
	source := nodeTopologySourceFunc(func(ctx context.Context) (map[string]NodeTopology, error) {
		calls++
		if calls == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return map[string]NodeTopology{
			"worker-0": {
				KubernetesNode:      "k8s-node-1",
				NVLinkInstanceGroup: "nvlig-1",
				SlurmNodeSetName:    "gpu-workers",
			},
		}, nil
	})
	collector := newMetricsCollector(&fake.MockClient{}, slurmapi.ListJobsParams{}, source)
	collector.nodeTopologyTimeout = 10 * time.Millisecond

	err := collector.refreshNodeTopologies(context.Background(), 1)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, collector.refreshNodeTopologies(context.Background(), 2))

	assert.Equal(t, 2, calls)
	assert.Equal(t, map[string]NodeTopology{
		"worker-0": {
			KubernetesNode:      "k8s-node-1",
			NVLinkInstanceGroup: "nvlig-1",
			SlurmNodeSetName:    "gpu-workers",
		},
	}, collector.state.Load().nodeTopologies)
}

func TestMetricsCollector_Collect_Success(t *testing.T) {
	log.SetLogger(zap.New(zap.UseDevMode(true)))

	synctest.Test(t, func(t *testing.T) {
		mockClient := &fake.MockClient{}
		collector := newTestMetricsCollector(mockClient)

		// Mock successful ListNodes response
		longReservation := strings.Repeat("r", maxReservationNameLength+10)
		testNodes := []slurmapi.Node{
			{
				Name:       "node-1",
				InstanceID: "instance-1",
				States: map[api.V0044NodeState]struct{}{
					api.V0044NodeStateALLOCATED: {},
				},
				Tres:                "cpu=16,mem=191356M,gres/gpu=2",
				Address:             "10.0.0.1",
				Reservation:         longReservation,
				CPUs:                ptr.To(int32(16)),
				AllocCPUs:           ptr.To(int32(8)),
				AllocIdleCPUs:       ptr.To(int32(8)),
				EffectiveCPUs:       ptr.To(int32(16)),
				AllocMemoryMB:       ptr.To(int64(64000)),
				RealMemoryMB:        ptr.To(int64(191356)),
				FreeMemoryMB:        ptr.To(int64(120000)),
				SpecializedMemoryMB: ptr.To(int64(0)),
				Partitions:          []string{"gpu"},
			},
			{
				Name:       "node-2",
				InstanceID: "instance-2",
				States: map[api.V0044NodeState]struct{}{
					api.V0044NodeStateIDLE:  {},
					api.V0044NodeStateDRAIN: {},
				},
				Tres:                "cpu=8,mem=64000M,gres/gpu=1",
				Address:             "10.0.0.2",
				CPUs:                ptr.To(int32(8)),
				AllocCPUs:           ptr.To(int32(0)),
				AllocIdleCPUs:       ptr.To(int32(8)),
				EffectiveCPUs:       ptr.To(int32(8)),
				AllocMemoryMB:       ptr.To(int64(0)),
				RealMemoryMB:        ptr.To(int64(64000)),
				FreeMemoryMB:        ptr.To(int64(50000)),
				SpecializedMemoryMB: ptr.To(int64(0)),
				Partitions:          []string{"main"},
			},
		}

		// Mock GetDiag response with realistic data
		serverThreadCount := int32(1)
		testDiag := &slurmapi.Diag{
			Statistics: slurmapi.Statistics{
				ServerThreadCount: &serverThreadCount,
			},
		}

		arrayTaskID := int32(42)
		userID := int32(1000)

		// Define timestamps for the test job
		submitTime := metav1.NewTime(time.Unix(1722697200, 0)) // 2024-08-03 10:00:00 UTC
		startTime := metav1.NewTime(time.Unix(1722697230, 0))  // 2024-08-03 10:00:30 UTC

		// Mock successful ListJobs response
		testJobs := []slurmapi.Job{
			{
				ID:             12345,
				Name:           "test_job",
				State:          "RUNNING",
				StateReason:    "None",
				Partition:      "gpu",
				UserName:       "testuser",
				UserMail:       "testuser@example.com",
				UserID:         &userID,
				StandardError:  "/path/to/stderr",
				StandardOutput: "/path/to/stdout",
				Nodes:          "node-[1,2]",
				ArrayJobID:     nil,
				ArrayTaskID:    &arrayTaskID,
				SubmitTime:     &submitTime,
				StartTime:      &startTime,
				EndTime:        nil, // Job is still running
				TresAllocated:  "cpu=4,mem=64000M",
				CPUs:           ptr.To(int32(4)),
			},
		}

		// Advance time by 10 seconds to create meaningful GPU seconds values
		// GPU seconds calculation: gpuSecondsInc = timeDelta * gpuCount
		// Expected: node-1 (2 GPUs) = 20, node-2 (1 GPU) = 10
		time.Sleep(10 * time.Second)

		setupCollectorWithMockedData(t, collector, mockClient, testNodes, testJobs, testDiag)

		ch := make(chan prometheus.Metric, 20)
		go func() {
			collector.Collect(ch)
			close(ch)
		}()

		var metrics []prometheus.Metric
		for metric := range ch {
			metrics = append(metrics, metric)
		}

		// Should have at least: 2 node info + 1 job info + 1 job node + GPU seconds metrics
		assert.GreaterOrEqual(t, len(metrics), 4)

		var metricsText []string
		for _, metric := range metrics {
			metricsText = append(metricsText, toPrometheusLikeString(t, metric))
		}

		// Assert node info metrics exist (use label substring checks to be robust against label additions/order)
		assertMetricHasLabels(t, metricsText, []string{`node_name="node-1"`, `instance_id="instance-1"`, `state_base="ALLOCATED"`, `state_is_drain="false"`, fmt.Sprintf(`reservation_name="%s"`, longReservation[:maxReservationNameLength])})
		assertMetricHasLabels(t, metricsText, []string{`node_name="node-2"`, `instance_id="instance-2"`, `state_base="IDLE"`, `state_is_drain="true"`})

		expectedMetrics := []string{
			`GAUGE; slurm_node_cpus_total{node_name="node-1"} 16`,
			`GAUGE; slurm_node_cpus_allocated{node_name="node-1"} 8`,
			`GAUGE; slurm_node_cpus_idle{node_name="node-1"} 8`,
			`GAUGE; slurm_node_cpus_effective{node_name="node-1"} 16`,
			`GAUGE; slurm_node_memory_total_bytes{node_name="node-1"} 2.00651309056e+11`,
			`GAUGE; slurm_node_memory_allocated_bytes{node_name="node-1"} 6.7108864e+10`,
			`GAUGE; slurm_node_memory_free_bytes{node_name="node-1"} 1.2582912e+11`,
			`GAUGE; slurm_node_memory_effective_bytes{node_name="node-1"} 2.00651309056e+11`,
			`GAUGE; slurm_node_partition{node_name="node-1",partition="gpu"} 1`,
			`GAUGE; slurm_node_partition{node_name="node-2",partition="main"} 1`,
			`COUNTER; slurm_node_gpu_seconds_total{node_name="node-1",state_base="ALLOCATED",state_is_drain="false",state_is_maintenance="false",state_is_reserved="false"} 20`,
			`COUNTER; slurm_node_gpu_seconds_total{node_name="node-2",state_base="IDLE",state_is_drain="true",state_is_maintenance="false",state_is_reserved="false"} 10`,
			`GAUGE; slurm_job_info{array_job_id="",array_task_id="42",end_time="",finished_time="",job_id="12345",job_name="test_job",job_state="RUNNING",job_state_reason="None",slurm_partition="gpu",standard_error="/path/to/stderr",standard_output="/path/to/stdout",start_time="1722697230",submit_time="1722697200",user_id="1000",user_mail="testuser@example.com",user_name="testuser"} 1`,
			`GAUGE; slurm_node_job{job_id="12345",node_name="node-1",nodeset_name="",nvlink_instance_group=""} 1`,
			`GAUGE; slurm_node_job{job_id="12345",node_name="node-2",nodeset_name="",nvlink_instance_group=""} 1`,
			`GAUGE; slurm_job_cpus{job_id="12345"} 4`,
			`GAUGE; slurm_job_memory_bytes{job_id="12345"} 6.7108864e+10`,
			`GAUGE; slurm_controller_server_thread_count 1`,
		}

		for _, expected := range expectedMetrics {
			assert.Contains(t, metricsText, expected)
		}

		mockClient.AssertExpectations(t)
	})
}

func TestMetricsCollector_NodeRebootFlags(t *testing.T) {
	cases := []struct {
		name         string
		rebootStates []api.V0044NodeState
		requested    string
		issued       string
	}{
		{
			name:         "reboot requested",
			rebootStates: []api.V0044NodeState{api.V0044NodeStateREBOOTREQUESTED},
			requested:    "true",
		},
		{
			name:         "reboot issued",
			rebootStates: []api.V0044NodeState{api.V0044NodeStateREBOOTISSUED},
			issued:       "true",
		},
		{
			name:         "both reboot flags",
			rebootStates: []api.V0044NodeState{api.V0044NodeStateREBOOTREQUESTED, api.V0044NodeStateREBOOTISSUED},
			requested:    "true",
			issued:       "true",
		},
		{name: "reboot flags cleared"},
	}

	mockClient := &fake.MockClient{}
	collector := newTestMetricsCollector(mockClient)
	registry := prometheus.NewRegistry()
	require.NoError(t, registry.Register(collector))

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := testNode("worker-0")
			node.States[api.V0044NodeStateDRAIN] = struct{}{}
			for _, state := range tc.rebootStates {
				node.States[state] = struct{}{}
			}
			mockClient.EXPECT().ListNodes(mock.Anything).Return([]slurmapi.Node{node}, nil).Once()
			require.NoError(t, collector.refreshNodes(t.Context(), nextNodesSequence(collector)))

			families, err := registry.Gather()
			require.NoError(t, err)
			var nodeMetrics []*dto.Metric
			for _, family := range families {
				if family.GetName() == "slurm_node_info" {
					nodeMetrics = family.GetMetric()
					break
				}
			}
			require.Len(t, nodeMetrics, 1)
			metric := nodeMetrics[0]
			assert.Equal(t, 1.0, metric.GetGauge().GetValue())
			labels := make(map[string]string, len(metric.GetLabel()))
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			assert.Subset(t, labels, map[string]string{
				"node_name":                 node.Name,
				"state_base":                "IDLE",
				"state_is_drain":            "true",
				"state_is_reboot_requested": tc.requested,
				"state_is_reboot_issued":    tc.issued,
			})
		})
	}
}

func TestMetricsCollector_NodeFails(t *testing.T) {
	log.SetLogger(zap.New(zap.UseDevMode(true)))

	t.Run("NodeFails", func(t *testing.T) {
		mockClient := &fake.MockClient{}
		collector := newTestMetricsCollector(mockClient)

		// Mock nodes with different states to test the node fails metric with new labels
		testNodes := []slurmapi.Node{
			{
				Name:       "node-maintenance",
				InstanceID: "instance-maintenance",
				States: map[api.V0044NodeState]struct{}{
					api.V0044NodeStateIDLE:        {},
					api.V0044NodeStateMAINTENANCE: {},
				},
				Tres:    "cpu=8,mem=64000M,gres/gpu=1",
				Address: "10.0.0.3",
			},
			{
				Name:       "node-reserved",
				InstanceID: "instance-reserved",
				States: map[api.V0044NodeState]struct{}{
					api.V0044NodeStateIDLE:     {},
					api.V0044NodeStateRESERVED: {},
				},
				Tres:    "cpu=8,mem=64000M,gres/gpu=1",
				Address: "10.0.0.4",
			},
		}

		serverThreadCount := int32(1)
		testDiag := &slurmapi.Diag{
			Statistics: slurmapi.Statistics{
				ServerThreadCount: &serverThreadCount,
			},
		}

		setupCollectorWithMockedData(t, collector, mockClient, testNodes, []slurmapi.Job{}, testDiag)

		// First collect - establish baseline
		ch := make(chan prometheus.Metric, 20)
		go func() {
			collector.Collect(ch)
			close(ch)
		}()

		var metrics []prometheus.Metric
		for metric := range ch {
			metrics = append(metrics, metric)
		}

		var metricsText []string
		for _, metric := range metrics {
			metricsText = append(metricsText, toPrometheusLikeString(t, metric))
		}

		// Check specific state combinations for node info metrics
		// Assert node info metrics exist for these nodes
		assertMetricHasLabels(t, metricsText, []string{`node_name="node-maintenance"`, `instance_id="instance-maintenance"`, `state_base="IDLE"`, `state_is_maintenance="true"`})
		assertMetricHasLabels(t, metricsText, []string{`node_name="node-reserved"`, `instance_id="instance-reserved"`, `state_base="IDLE"`, `state_is_reserved="true"`})

		// Check that GPU seconds metrics include all the new labels
		foundMaintenanceGPU := false
		foundReservedGPU := false
		for _, metric := range metricsText {
			if strings.Contains(metric, `slurm_node_gpu_seconds_total{node_name="node-maintenance",state_base="IDLE",state_is_drain="false",state_is_maintenance="true",state_is_reserved="false"}`) {
				foundMaintenanceGPU = true
			}
			if strings.Contains(metric, `slurm_node_gpu_seconds_total{node_name="node-reserved",state_base="IDLE",state_is_drain="false",state_is_maintenance="false",state_is_reserved="true"}`) {
				foundReservedGPU = true
			}
		}
		assert.True(t, foundMaintenanceGPU, "Expected to find maintenance node GPU seconds metric with new labels")
		assert.True(t, foundReservedGPU, "Expected to find reserved node GPU seconds metric with new labels")

		// Create a new slice with the drained node to trigger a node fail with the new labels
		drainedNodes := []slurmapi.Node{
			{
				Name:       "node-maintenance",
				InstanceID: "instance-maintenance",
				States: map[api.V0044NodeState]struct{}{
					api.V0044NodeStateIDLE:        {},
					api.V0044NodeStateMAINTENANCE: {},
					api.V0044NodeStateDRAIN:       {},
				},
				Tres:    "cpu=8,mem=64000M,gres/gpu=1",
				Address: "10.0.0.3",
				Reason: &slurmapi.NodeReason{
					Reason:    "maintenance drain triggered",
					ChangedAt: time.Now(),
				},
			},
			testNodes[1], // Keep the second node unchanged
		}

		// Create a new mock for the second call to avoid mock state issues
		mockClient = &fake.MockClient{}
		mockClient.EXPECT().ListNodes(mock.Anything).Return(drainedNodes, nil)

		// Create a new collector with the new mock for the second test phase
		oldState := collector.state.Load()
		collector = newTestMetricsCollector(mockClient)
		// Copy the state from the previous collector to maintain continuity
		collector.state.Store(oldState)

		ctx := context.Background()
		err := collector.refreshNodes(ctx, nextNodesSequence(collector))
		assert.NoError(t, err)

		// Second collect - should now show the node fails metric
		ch = make(chan prometheus.Metric, 20)
		go func() {
			collector.Collect(ch)
			close(ch)
		}()

		metrics = nil
		for metric := range ch {
			metrics = append(metrics, metric)
		}

		metricsText = nil
		for _, metric := range metrics {
			metricsText = append(metricsText, toPrometheusLikeString(t, metric))
		}

		// Check that node fails metric includes all the new labels
		expectedNodeFailsMetric := `COUNTER; slurm_node_fails_total{node_name="node-maintenance",reason="maintenance drain triggered",state_base="IDLE",state_is_drain="true",state_is_maintenance="true",state_is_reserved="false"} 1`
		assert.Contains(t, metricsText, expectedNodeFailsMetric)

		// Check that node info metric also includes the reason field for the drained node
		assertMetricHasLabels(t, metricsText, []string{`node_name="node-maintenance"`, `instance_id="instance-maintenance"`, `reason="maintenance drain triggered"`, `state_is_drain="true"`, `state_is_maintenance="true"`})

		mockClient.AssertExpectations(t)
	})
}

func TestMetricsCollector_RPCMetrics_Success(t *testing.T) {
	log.SetLogger(zap.New(zap.UseDevMode(true)))

	synctest.Test(t, func(t *testing.T) {
		mockClient := &fake.MockClient{}
		collector := newTestMetricsCollector(mockClient)

		// Mock realistic RPC diagnostics data based on production output
		serverThreadCount := int32(1)
		rpcsByMessageType := []slurmapi.RPCByType{
			{
				MessageType: "REQUEST_NODE_INFO",
				Count:       576,
				TotalTime:   61410,
			},
			{
				MessageType: "REQUEST_JOB_INFO",
				Count:       288,
				TotalTime:   30218,
			},
			{
				MessageType: "REQUEST_PING",
				Count:       414,
				TotalTime:   14239,
			},
		}
		rpcsByUser := []slurmapi.RPCByUser{
			{
				User:      "root",
				UserId:    0,
				Count:     2423,
				TotalTime: 172774,
			},
			{
				User:      "testuser",
				UserId:    1000,
				Count:     100,
				TotalTime: 5000,
			},
		}

		testDiag := &slurmapi.Diag{
			Statistics: slurmapi.Statistics{
				ServerThreadCount: &serverThreadCount,
				RpcsByMessageType: &rpcsByMessageType,
				RpcsByUser:        &rpcsByUser,
			},
		}

		setupCollectorWithMockedData(t, collector, mockClient, []slurmapi.Node{}, []slurmapi.Job{}, testDiag)

		ch := make(chan prometheus.Metric, 50)
		go func() {
			collector.Collect(ch)
			close(ch)
		}()

		var metrics []prometheus.Metric
		for metric := range ch {
			metrics = append(metrics, metric)
		}

		var metricsText []string
		for _, metric := range metrics {
			metricsText = append(metricsText, toPrometheusLikeString(t, metric))
		}

		// Verify controller metrics
		assert.Contains(t, metricsText, `GAUGE; slurm_controller_server_thread_count 1`)

		// Verify RPC calls by message type
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_calls_total{message_type="REQUEST_NODE_INFO"} 576`)
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_calls_total{message_type="REQUEST_JOB_INFO"} 288`)
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_calls_total{message_type="REQUEST_PING"} 414`)

		// Verify RPC duration by message type (converted from microseconds to seconds)
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_duration_seconds_total{message_type="REQUEST_NODE_INFO"} 0.06141`)
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_duration_seconds_total{message_type="REQUEST_JOB_INFO"} 0.030218`)
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_duration_seconds_total{message_type="REQUEST_PING"} 0.014239`)

		// Verify RPC calls by user
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_user_calls_total{user="root",user_id="0"} 2423`)
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_user_calls_total{user="testuser",user_id="1000"} 100`)

		// Verify RPC duration by user (converted from microseconds to seconds)
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_user_duration_seconds_total{user="root",user_id="0"} 0.172774`)
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_user_duration_seconds_total{user="testuser",user_id="1000"} 0.005`)

		mockClient.AssertExpectations(t)
	})
}

func TestMetricsCollector_RPCMetrics_EdgeCases(t *testing.T) {
	log.SetLogger(zap.New(zap.UseDevMode(true)))

	t.Run("edge cases", func(t *testing.T) {
		mockClient := &fake.MockClient{}
		collector := newTestMetricsCollector(mockClient)

		serverThreadCount := int32(0)
		rpcsByMessageType := []slurmapi.RPCByType{
			{
				MessageType: "ZERO_COUNT",
				Count:       0,
				TotalTime:   1000,
			},
			{
				MessageType: "ZERO_TIME",
				Count:       10,
				TotalTime:   0,
			},
			{
				MessageType: "NORMAL",
				Count:       1,
				TotalTime:   1,
			},
		}
		rpcsByUser := []slurmapi.RPCByUser{
			{
				User:      "zero_user",
				UserId:    999,
				Count:     0,
				TotalTime: 5000,
			},
			{
				User:      "normal_user",
				UserId:    1001,
				Count:     1,
				TotalTime: 1,
			},
		}

		testDiag := &slurmapi.Diag{
			Statistics: slurmapi.Statistics{
				ServerThreadCount: &serverThreadCount,
				RpcsByMessageType: &rpcsByMessageType,
				RpcsByUser:        &rpcsByUser,
			},
		}

		setupCollectorWithMockedData(t, collector, mockClient, []slurmapi.Node{}, []slurmapi.Job{}, testDiag)

		ch := make(chan prometheus.Metric, 50)
		go func() {
			collector.Collect(ch)
			close(ch)
		}()

		var metrics []prometheus.Metric
		for metric := range ch {
			metrics = append(metrics, metric)
		}

		var metricsText []string
		for _, metric := range metrics {
			metricsText = append(metricsText, toPrometheusLikeString(t, metric))
		}

		// Should emit zero controller thread count
		assert.Contains(t, metricsText, `GAUGE; slurm_controller_server_thread_count 0`)

		for _, metricText := range metricsText {
			if strings.Contains(metricText, `message_type="ZERO_COUNT"`) {
				assert.Contains(t, metricText, `slurm_controller_rpc_duration_seconds_total`)
			}
			if strings.Contains(metricText, `user="zero_user"`) {
				assert.Contains(t, metricText, `slurm_controller_rpc_user_duration_seconds_total`)
			}
		}

		// Should emit non-zero metrics
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_calls_total{message_type="ZERO_TIME"} 10`)
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_calls_total{message_type="NORMAL"} 1`)

		// Should NOT emit zero duration metrics
		for _, metricText := range metricsText {
			assert.NotContains(t, metricText, `slurm_controller_rpc_duration_seconds_total{message_type="ZERO_TIME"}`)
		}

		// Should emit very small duration
		assert.Contains(t, metricsText, `COUNTER; slurm_controller_rpc_duration_seconds_total{message_type="NORMAL"} 1e-06`)

		mockClient.AssertExpectations(t)
	})
}

func TestMetricsCollector_GetDiag_APIError(t *testing.T) {
	log.SetLogger(zap.New(zap.UseDevMode(true)))

	t.Run("API error handling", func(t *testing.T) {
		mockClient := &fake.MockClient{}
		collector := newTestMetricsCollector(mockClient)

		// Mock successful node and job calls
		testNodes := []slurmapi.Node{
			{
				Name:       "test-node",
				InstanceID: "test-instance",
				States: map[api.V0044NodeState]struct{}{
					api.V0044NodeStateIDLE: {},
				},
				Tres:    "cpu=4,mem=8000M,gres/gpu=0",
				Address: "10.0.0.1",
			},
		}

		mockClient.EXPECT().ListNodes(mock.Anything).Return(testNodes, nil)
		mockClient.EXPECT().ListJobsWithParams(mock.Anything, mock.Anything).Return([]slurmapi.Job{}, nil)
		mockClient.EXPECT().GetDiag(mock.Anything).Return(nil, assert.AnError)

		ctx := context.Background()
		require.NoError(t, collector.refreshNodes(ctx, nextNodesSequence(collector)))
		require.NoError(t, collector.refreshJobs(ctx, nextJobsSequence(collector)))
		err := collector.refreshDiag(ctx, nextDiagSequence(collector))
		assert.Error(t, err)

		// Verify that diag is nil in the state due to API error
		currentState := collector.state.Load()
		assert.NotNil(t, currentState)
		assert.Nil(t, currentState.diag) // diag should be nil due to API error

		ch := make(chan prometheus.Metric, 50)
		go func() {
			collector.Collect(ch)
			close(ch)
		}()

		var metrics []prometheus.Metric
		for metric := range ch {
			metrics = append(metrics, metric)
		}

		var metricsText []string
		for _, metric := range metrics {
			metricsText = append(metricsText, toPrometheusLikeString(t, metric))
		}

		// Should still have node metrics (proving other metrics continue to work)
		assertMetricHasLabels(t, metricsText, []string{`node_name="test-node"`, `instance_id="test-instance"`, `state_base="IDLE"`})

		// Should NOT have any RPC metrics due to GetDiag failure
		for _, metricText := range metricsText {
			assert.NotContains(t, metricText, `slurm_controller_rpc_`)
			assert.NotContains(t, metricText, `slurm_controller_server_thread_count`)
		}

		mockClient.AssertExpectations(t)
	})
}

func TestMetricsCollector_GetDiag_NilFields(t *testing.T) {
	log.SetLogger(zap.New(zap.UseDevMode(true)))

	synctest.Test(t, func(t *testing.T) {
		mockClient := &fake.MockClient{}
		collector := newTestMetricsCollector(mockClient)

		// Mock GetDiag response with nil fields
		testDiag := &slurmapi.Diag{
			Statistics: slurmapi.Statistics{
				ServerThreadCount: nil, // Should not emit metric
				RpcsByMessageType: nil, // Should not emit metrics
				RpcsByUser:        nil, // Should not emit metrics
			},
		}

		setupCollectorWithMockedData(t, collector, mockClient, []slurmapi.Node{}, []slurmapi.Job{}, testDiag)

		ch := make(chan prometheus.Metric, 50)
		go func() {
			collector.Collect(ch)
			close(ch)
		}()

		var metrics []prometheus.Metric
		for metric := range ch {
			metrics = append(metrics, metric)
		}

		var metricsText []string
		for _, metric := range metrics {
			metricsText = append(metricsText, toPrometheusLikeString(t, metric))
		}

		// Should NOT have any RPC metrics when all fields are nil
		for _, metricText := range metricsText {
			assert.NotContains(t, metricText, `slurm_controller_rpc_`)
			assert.NotContains(t, metricText, `slurm_controller_server_thread_count`)
		}

		mockClient.AssertExpectations(t)
	})
}

// toPrometheusLikeString returns metric text representation like Prometheus does, with some extra additions.
// E.g.:
// GAUGE; slurm_node_info{address="10.0.0.1",instance_id="computeinstance-xyz",node_name="worker-0",reason="",reservation_name="",state_base="idle",state_is_drain="false",state_is_maintenance="false",state_is_reserved="false"} 1
func TestMetricsCollector_JobMetrics_FinishedTime(t *testing.T) {
	log.SetLogger(zap.New(zap.UseDevMode(true)))

	synctest.Test(t, func(t *testing.T) {
		mockClient := &fake.MockClient{}
		collector := newTestMetricsCollector(mockClient)

		now := time.Now()
		submitTime := metav1.NewTime(now.Add(-60 * time.Second)) // 1 minute ago
		startTime := metav1.NewTime(now.Add(-31 * time.Second))  // 31 seconds ago
		endTime := metav1.NewTime(now)                           // now (for completed jobs)
		zeroTime := metav1.NewTime(time.Unix(0, 0))              // Unix epoch (should be treated as empty)
		userID := int32(1000)

		testJobs := []slurmapi.Job{
			{
				// Completed job - should have finished_time
				ID:             12345,
				Name:           "completed_job",
				State:          "COMPLETED",
				StateReason:    "None",
				Partition:      "gpu",
				UserName:       "testuser",
				UserMail:       "testuser@example.com",
				UserID:         &userID,
				StandardError:  "/path/to/stderr1",
				StandardOutput: "/path/to/stdout1",
				Nodes:          "node-1",
				SubmitTime:     &submitTime,
				StartTime:      &startTime,
				EndTime:        &endTime,
			},
			{
				// Running job - should NOT have finished_time
				ID:             12346,
				Name:           "running_job",
				State:          "RUNNING",
				StateReason:    "None",
				Partition:      "cpu",
				UserName:       "testuser",
				UserMail:       "testuser@example.com",
				UserID:         &userID,
				StandardError:  "/path/to/stderr2",
				StandardOutput: "/path/to/stdout2",
				Nodes:          "node-2",
				SubmitTime:     &submitTime,
				StartTime:      &startTime,
				EndTime:        &endTime, // Future forecast end time
			},
			{
				// Failed job with zero EndTime - should NOT have finished_time
				ID:             12347,
				Name:           "failed_job_no_end",
				State:          "FAILED",
				StateReason:    "OutOfMemory",
				Partition:      "cpu",
				UserName:       "testuser",
				UserMail:       "testuser@example.com",
				UserID:         &userID,
				StandardError:  "/path/to/stderr3",
				StandardOutput: "/path/to/stdout3",
				Nodes:          "node-3",
				SubmitTime:     &submitTime,
				StartTime:      &startTime,
				EndTime:        &zeroTime,
			},
			{
				// Job with zero times - should have empty time strings
				ID:             12348,
				Name:           "pending_job",
				State:          "PENDING",
				StateReason:    "Resources",
				Partition:      "cpu",
				UserName:       "testuser",
				UserMail:       "testuser@example.com",
				UserID:         &userID,
				StandardError:  "/path/to/stderr4",
				StandardOutput: "/path/to/stdout4",
				Nodes:          "",
				SubmitTime:     &submitTime,
				StartTime:      &zeroTime,
				EndTime:        &zeroTime,
			},
		}

		// Mock GetDiag response
		serverThreadCount := int32(1)
		testDiag := &slurmapi.Diag{
			Statistics: slurmapi.Statistics{
				ServerThreadCount: &serverThreadCount,
			},
		}

		setupCollectorWithMockedData(t, collector, mockClient, []slurmapi.Node{}, testJobs, testDiag)

		ch := make(chan prometheus.Metric, 20)
		go func() {
			collector.Collect(ch)
			close(ch)
		}()

		var metrics []prometheus.Metric
		for metric := range ch {
			metrics = append(metrics, metric)
		}

		var metricsText []string
		for _, metric := range metrics {
			metricsText = append(metricsText, toPrometheusLikeString(t, metric))
		}

		submitTimeStr := strconv.FormatInt(submitTime.Unix(), 10)
		startTimeStr := strconv.FormatInt(startTime.Unix(), 10)
		endTimeStr := strconv.FormatInt(endTime.Unix(), 10)

		expectedJobMetrics := []string{
			// Completed job has finished_time
			fmt.Sprintf(`GAUGE; slurm_job_info{array_job_id="",array_task_id="",end_time="%s",finished_time="%s",job_id="12345",job_name="completed_job",job_state="COMPLETED",job_state_reason="None",slurm_partition="gpu",standard_error="/path/to/stderr1",standard_output="/path/to/stdout1",start_time="%s",submit_time="%s",user_id="1000",user_mail="testuser@example.com",user_name="testuser"} 1`, endTimeStr, endTimeStr, startTimeStr, submitTimeStr),
			// Running job has no finished_time
			fmt.Sprintf(`GAUGE; slurm_job_info{array_job_id="",array_task_id="",end_time="%s",finished_time="",job_id="12346",job_name="running_job",job_state="RUNNING",job_state_reason="None",slurm_partition="cpu",standard_error="/path/to/stderr2",standard_output="/path/to/stdout2",start_time="%s",submit_time="%s",user_id="1000",user_mail="testuser@example.com",user_name="testuser"} 1`, endTimeStr, startTimeStr, submitTimeStr),
			// Failed job with zero EndTime has no finished_time and empty end_time
			fmt.Sprintf(`GAUGE; slurm_job_info{array_job_id="",array_task_id="",end_time="",finished_time="",job_id="12347",job_name="failed_job_no_end",job_state="FAILED",job_state_reason="OutOfMemory",slurm_partition="cpu",standard_error="/path/to/stderr3",standard_output="/path/to/stdout3",start_time="%s",submit_time="%s",user_id="1000",user_mail="testuser@example.com",user_name="testuser"} 1`, startTimeStr, submitTimeStr),
			// Pending job has empty start_time and end_time
			fmt.Sprintf(`GAUGE; slurm_job_info{array_job_id="",array_task_id="",end_time="",finished_time="",job_id="12348",job_name="pending_job",job_state="PENDING",job_state_reason="Resources",slurm_partition="cpu",standard_error="/path/to/stderr4",standard_output="/path/to/stdout4",start_time="",submit_time="%s",user_id="1000",user_mail="testuser@example.com",user_name="testuser"} 1`, submitTimeStr),
		}

		for _, expected := range expectedJobMetrics {
			assert.Contains(t, metricsText, expected)
		}

		assert.Contains(t, metricsText, `GAUGE; slurm_job_duration_seconds{job_id="12345"} 31`)
		// Running job should have duration > 30 seconds (started 31 seconds ago, so duration will be 31 seconds)
		foundRunningDuration := false
		for _, metric := range metricsText {
			if strings.Contains(metric, `slurm_job_duration_seconds{job_id="12346"}`) {
				foundRunningDuration = true
				// Extract the duration value
				parts := strings.Split(metric, " ")
				if len(parts) == 3 {
					duration, err := strconv.ParseFloat(parts[2], 64)
					assert.NoError(t, err)
					assert.Greater(t, duration, 30.0, "Running job duration should be > 30 seconds")
				}
			}
		}
		assert.True(t, foundRunningDuration, "Should find duration metric for running job")
		// Failed job with zero end time should NOT have duration metric (terminal state without valid end time)
		for _, metric := range metricsText {
			assert.NotContains(t, metric, `slurm_job_duration_seconds{job_id="12347"}`)
		}
		// Pending job with zero start time should NOT have duration metric
		for _, metric := range metricsText {
			assert.NotContains(t, metric, `slurm_job_duration_seconds{job_id="12348"}`)
		}

		mockClient.AssertExpectations(t)
	})
}

func toPrometheusLikeString(t *testing.T, metric prometheus.Metric) string {
	var pb dto.Metric
	if err := metric.Write(&pb); err != nil {
		return fmt.Sprintf("getting metric dto: %v", err)
	}

	desc := metric.Desc()
	metricName := desc.String()

	parts := strings.Split(metricName, `"`)
	if len(parts) >= 3 {
		// The metric name is typically the second quoted string, e.g.:
		// Desc{fqName: "soperator_cluster_info", help: "Soperator cluster information", constLabels: {soperator_version="test-version"}, variableLabels: {}}
		metricName = parts[1]
	}

	var metricType string
	var value float64

	switch {
	case pb.GetGauge() != nil:
		metricType = "GAUGE"
		value = pb.GetGauge().GetValue()
	case pb.GetCounter() != nil:
		metricType = "COUNTER"
		value = pb.GetCounter().GetValue()
	case pb.GetHistogram() != nil:
		metricType = "HISTOGRAM"
		value = float64(pb.GetHistogram().GetSampleCount())
	default:
		t.Fatalf("metric %q has unexpected type", metricName)
	}

	var labelPairs []string
	for _, labelPair := range pb.GetLabel() {
		labelPairs = append(labelPairs, fmt.Sprintf(`%s="%s"`,
			labelPair.GetName(), labelPair.GetValue()))
	}

	labelsString := ""
	if len(labelPairs) > 0 {
		labelsString = "{" + strings.Join(labelPairs, ",") + "}"
	}

	return fmt.Sprintf("%s; %s%s %g", metricType, metricName, labelsString, value)
}

// assertMetricHasLabels asserts that among metricsText there's at least one metric
// with metricName and all required label substrings present.
func assertMetricHasLabels(t *testing.T, metricsText []string, required []string) {
	metricName := "slurm_node_info"
	for _, m := range metricsText {
		if !strings.Contains(m, metricName) {
			continue
		}
		ok := true
		for _, r := range required {
			if !strings.Contains(m, r) {
				ok = false
				break
			}
		}
		if ok {
			return
		}
	}
	t.Fatalf("no metric %q containing required labels %v found; metrics: %v", metricName, required, metricsText)
}

func TestMetricsCollector_WithMonitoringMetrics(t *testing.T) {
	log.SetLogger(zap.New(zap.UseDevMode(true)))

	synctest.Test(t, func(t *testing.T) {
		mockClient := &fake.MockClient{}
		collector := newTestMetricsCollector(mockClient)

		// Mock successful response
		testNodes := []slurmapi.Node{
			{
				Name:       "node-1",
				InstanceID: "instance-1",
				Address:    "10.0.0.1",
				States: map[api.V0044NodeState]struct{}{
					api.V0044NodeStateIDLE: {},
				},
				Tres: "cpu=8,mem=32000,billing=8,gres/gpu=2",
			},
		}

		testJobs := []slurmapi.Job{
			{
				ID:    123,
				Name:  "test-job",
				State: "RUNNING",
			},
		}

		serverThreadCount := int32(1)
		testDiag := &slurmapi.Diag{
			Statistics: slurmapi.Statistics{
				ServerThreadCount: &serverThreadCount,
			},
		}

		// Setup mocks for successful collection
		mockClient.EXPECT().ListNodes(mock.Anything).Return(testNodes, nil)
		mockClient.EXPECT().ListJobsWithParams(mock.Anything, mock.Anything).Return(testJobs, nil)
		mockClient.EXPECT().GetDiag(mock.Anything).Return(testDiag, nil)

		ctx := context.Background()
		registry := prometheus.NewRegistry()
		require.NoError(t, collector.Monitoring.Register(registry))

		require.NoError(t, collector.refreshNodes(ctx, nextNodesSequence(collector)))
		require.NoError(t, collector.refreshJobs(ctx, nextJobsSequence(collector)))
		require.NoError(t, collector.refreshDiag(ctx, nextDiagSequence(collector)))

		mockClientFail := &fake.MockClient{}
		collector.slurmAPIClient = mockClientFail
		mockClientFail.EXPECT().ListNodes(mock.Anything).Return(nil, assert.AnError).Once()
		require.Error(t, collector.refreshNodes(ctx, nextNodesSequence(collector)))

		// Collect metrics to trigger metric counting
		metricsChan := make(chan prometheus.Metric, 100)
		go func() {
			collector.Collect(metricsChan)
			close(metricsChan)
		}()

		var metricsCount int
		for range metricsChan {
			metricsCount++
		}

		// Verify monitoring metrics
		metricFamilies, err := registry.Gather()
		require.NoError(t, err)

		var exportedCount float64

		for _, mf := range metricFamilies {
			if len(mf.Metric) == 0 {
				continue
			}
			switch *mf.Name {
			case "slurm_exporter_metrics_exported":
				exportedCount = *mf.Metric[0].Gauge.Value
			}
		}

		t.Logf("Monitoring metrics: exported=%f, collected=%d", exportedCount, metricsCount)
		assert.Equal(t, float64(1), collectorErrorValue(metricFamilies, "nodes"))
		assert.Greater(t, exportedCount, float64(0), "Expected some metrics to be exported")
		assert.Greater(t, metricsCount, 0, "Expected some metrics to be collected")
	})
}

func TestMetricsCollector_NodeOutageAndDrainingMetrics(t *testing.T) {
	log.SetLogger(zap.New(zap.UseDevMode(true)))

	t.Run("track unavailability state transitions", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			mockClient := &fake.MockClient{}
			collector := newTestMetricsCollector(mockClient)

			healthyNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateIDLE: {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			// Setup initial healthy state
			setupCollectorWithMockedData(t, collector, mockClient, healthyNodes, []slurmapi.Job{}, nil)

			outageNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateDOWN: {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			mockClient.EXPECT().ListNodes(mock.Anything).Return(outageNodes, nil).Once()

			time.Sleep(100 * time.Millisecond)
			err := collector.refreshNodes(context.Background(), nextNodesSequence(collector))
			assert.NoError(t, err)

			recoveredNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateIDLE: {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			mockClient.EXPECT().ListNodes(mock.Anything).Return(recoveredNodes, nil).Once()

			time.Sleep(100 * time.Millisecond)
			err = collector.refreshNodes(context.Background(), nextNodesSequence(collector))
			assert.NoError(t, err)

			// Check state after recovery
			state := collector.state.Load()
			t.Logf("Current unavailability start times: %v", state.nodeUnavailabilityStartTimes)

			// Collect metrics
			ch := make(chan prometheus.Metric, 100)
			go func() {
				collector.Collect(ch)
				close(ch)
			}()

			var metrics []prometheus.Metric
			for metric := range ch {
				metrics = append(metrics, metric)
			}

			// Check for unavailability duration metric
			found := false
			for _, metric := range metrics {
				metricText := toPrometheusLikeString(t, metric)
				t.Logf("Metric: %s", metricText)
				if strings.Contains(metricText, "slurm_node_unavailability_duration_seconds") {
					found = true
					assert.Contains(t, metricText, "node_name=\"node1\"")
					// Should have at least 1 observation with total sum > 0
					dto := &dto.Metric{}
					_ = metric.Write(dto)
					assert.Greater(t, float64(dto.Histogram.GetSampleCount()), 0.0)
					assert.Greater(t, dto.Histogram.GetSampleSum(), 0.0)
					break
				}
			}
			assert.True(t, found, "Should have found unavailability duration metric")
		})
	})

	t.Run("track draining state transitions", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			mockClient := &fake.MockClient{}
			collector := newTestMetricsCollector(mockClient)

			allocatedNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateALLOCATED: {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			// Setup initial allocated state
			setupCollectorWithMockedData(t, collector, mockClient, allocatedNodes, []slurmapi.Job{}, nil)

			// Node starts draining (DRAIN+ALLOCATED)
			drainingNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateALLOCATED: {},
						api.V0044NodeStateDRAIN:     {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			mockClient.EXPECT().ListNodes(mock.Anything).Return(drainingNodes, nil).Once()

			time.Sleep(100 * time.Millisecond)
			err := collector.refreshNodes(context.Background(), nextNodesSequence(collector))
			assert.NoError(t, err)

			// Node finishes draining (back to IDLE)
			idleNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateIDLE: {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			mockClient.EXPECT().ListNodes(mock.Anything).Return(idleNodes, nil).Once()

			// Simulate more time passing
			time.Sleep(100 * time.Millisecond)
			err = collector.refreshNodes(context.Background(), nextNodesSequence(collector))
			assert.NoError(t, err)

			// Collect metrics
			ch := make(chan prometheus.Metric, 100)
			go func() {
				collector.Collect(ch)
				close(ch)
			}()

			var metrics []prometheus.Metric
			for metric := range ch {
				metrics = append(metrics, metric)
			}

			// Check for draining time metric
			found := false
			for _, metric := range metrics {
				metricText := toPrometheusLikeString(t, metric)
				if strings.Contains(metricText, "slurm_node_draining_duration_seconds") {
					found = true
					assert.Contains(t, metricText, "node_name=\"node1\"")
					// Should have at least 1 observation with total sum > 0
					dto := &dto.Metric{}
					_ = metric.Write(dto)
					assert.Greater(t, float64(dto.Histogram.GetSampleCount()), 0.0)
					assert.Greater(t, dto.Histogram.GetSampleSum(), 0.0)
					break
				}
			}
			assert.True(t, found, "Should have found draining time metric")

			mockClient.AssertExpectations(t)
		})
	})

	t.Run("IDLE+DRAIN is considered unavailability", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			mockClient := &fake.MockClient{}
			collector := newTestMetricsCollector(mockClient)

			healthyNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateIDLE: {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			// Setup initial healthy state
			setupCollectorWithMockedData(t, collector, mockClient, healthyNodes, []slurmapi.Job{}, nil)

			idleDrainNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateIDLE:  {},
						api.V0044NodeStateDRAIN: {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			mockClient.EXPECT().ListNodes(mock.Anything).Return(idleDrainNodes, nil).Once()

			err := collector.refreshNodes(context.Background(), nextNodesSequence(collector))
			assert.NoError(t, err)

			// Verify the node is tracked as in unavailability
			state := collector.state.Load()
			assert.Contains(t, state.nodeUnavailabilityStartTimes, "node1")
			assert.NotContains(t, state.nodeDrainingStartTimes, "node1") // Should not be draining

			mockClient.AssertExpectations(t)
		})
	})

	t.Run("DRAIN+MIXED is considered draining", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			mockClient := &fake.MockClient{}
			collector := newTestMetricsCollector(mockClient)

			mixedNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateMIXED: {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			// Setup initial mixed state
			setupCollectorWithMockedData(t, collector, mockClient, mixedNodes, []slurmapi.Job{}, nil)

			drainingMixedNodes := []slurmapi.Node{
				{
					Name:       "node1",
					InstanceID: "instance1",
					States: map[api.V0044NodeState]struct{}{
						api.V0044NodeStateMIXED: {},
						api.V0044NodeStateDRAIN: {},
					},
					Tres:    "cpu=4,mem=8000M,gres/gpu=1",
					Address: "10.0.0.1",
				},
			}

			mockClient.EXPECT().ListNodes(mock.Anything).Return(drainingMixedNodes, nil).Once()

			err := collector.refreshNodes(context.Background(), nextNodesSequence(collector))
			assert.NoError(t, err)

			// Verify the node is tracked as draining
			state := collector.state.Load()
			assert.Contains(t, state.nodeDrainingStartTimes, "node1")
			assert.NotContains(t, state.nodeUnavailabilityStartTimes, "node1") // Should not be in unavailability

			mockClient.AssertExpectations(t)
		})
	})
}

func TestNodeStateDetectionFunctions(t *testing.T) {
	t.Run("isNodeUnavailable", func(t *testing.T) {
		// DOWN state is unavailability
		downNode := slurmapi.Node{
			States: map[api.V0044NodeState]struct{}{
				api.V0044NodeStateDOWN: {},
			},
		}
		assert.True(t, isNodeUnavailable(downNode))

		// IDLE+DRAIN is unavailability
		idleDrainNode := slurmapi.Node{
			States: map[api.V0044NodeState]struct{}{
				api.V0044NodeStateIDLE:  {},
				api.V0044NodeStateDRAIN: {},
			},
		}
		assert.True(t, isNodeUnavailable(idleDrainNode))

		// Just IDLE is not unavailability
		idleNode := slurmapi.Node{
			States: map[api.V0044NodeState]struct{}{
				api.V0044NodeStateIDLE: {},
			},
		}
		assert.False(t, isNodeUnavailable(idleNode))

		// ALLOCATED+DRAIN is not unavailability (it's draining)
		allocDrainNode := slurmapi.Node{
			States: map[api.V0044NodeState]struct{}{
				api.V0044NodeStateALLOCATED: {},
				api.V0044NodeStateDRAIN:     {},
			},
		}
		assert.False(t, isNodeUnavailable(allocDrainNode))
	})

	t.Run("isNodeDraining", func(t *testing.T) {
		// DRAIN+ALLOCATED is draining
		drainAllocNode := slurmapi.Node{
			States: map[api.V0044NodeState]struct{}{
				api.V0044NodeStateALLOCATED: {},
				api.V0044NodeStateDRAIN:     {},
			},
		}
		assert.True(t, isNodeDraining(drainAllocNode))

		// DRAIN+MIXED is draining
		drainMixedNode := slurmapi.Node{
			States: map[api.V0044NodeState]struct{}{
				api.V0044NodeStateMIXED: {},
				api.V0044NodeStateDRAIN: {},
			},
		}
		assert.True(t, isNodeDraining(drainMixedNode))

		// DRAIN+IDLE is not draining (it's unavailability)
		drainIdleNode := slurmapi.Node{
			States: map[api.V0044NodeState]struct{}{
				api.V0044NodeStateIDLE:  {},
				api.V0044NodeStateDRAIN: {},
			},
		}
		assert.False(t, isNodeDraining(drainIdleNode))

		// No DRAIN flag means not draining
		allocNode := slurmapi.Node{
			States: map[api.V0044NodeState]struct{}{
				api.V0044NodeStateALLOCATED: {},
			},
		}
		assert.False(t, isNodeDraining(allocNode))

		// DOWN+DRAIN is not draining (it's unavailability)
		downDrainNode := slurmapi.Node{
			States: map[api.V0044NodeState]struct{}{
				api.V0044NodeStateDOWN:  {},
				api.V0044NodeStateDRAIN: {},
			},
		}
		assert.False(t, isNodeDraining(downDrainNode))
	})
}

func TestJobAllocatedResources_MemoryFallback(t *testing.T) {
	logger := zap.New(zap.UseDevMode(true))

	t.Run("MemoryPerNode with NodeCount → memory reported", func(t *testing.T) {
		job := slurmapi.Job{
			MemoryPerNode: ptr.To(int64(8192)),
			NodeCount:     ptr.To(int32(4)),
		}
		_, _, mem, memOK := jobAllocatedResources(logger, job)
		assert.True(t, memOK)
		assert.Equal(t, mbToBytes(8192*4), mem)
	})

	t.Run("MemoryPerNode without NodeCount → memory omitted", func(t *testing.T) {
		// Typical accounting-mode pending multi-node job: AllocationNodes=0 leaves NodeCount nil.
		// Reporting MemoryPerNode×1 would silently undercount; better to omit the metric.
		job := slurmapi.Job{
			MemoryPerNode: ptr.To(int64(8192)),
			NodeCount:     nil,
		}
		_, _, _, memOK := jobAllocatedResources(logger, job)
		assert.False(t, memOK)
	})

	t.Run("TresAllocated with mem wins over MemoryPerNode fallback", func(t *testing.T) {
		// For running jobs the TRES path takes precedence and the NodeCount fallback is irrelevant.
		job := slurmapi.Job{
			TresAllocated: "cpu=4,mem=16384M",
			MemoryPerNode: ptr.To(int64(8192)),
			NodeCount:     nil,
		}
		_, _, mem, memOK := jobAllocatedResources(logger, job)
		assert.True(t, memOK)
		assert.Equal(t, float64(16384*1024*1024), mem)
	})

	t.Run("TresRequested cpu used when TresAllocated empty", func(t *testing.T) {
		// Bug scenario: pending/DEADLINE accounting jobs have no allocation; Required.CPUs is
		// the per-task minimum (often 1). The requested-TRES fallback is what makes the metric
		// reflect what the user actually requested.
		job := slurmapi.Job{
			TresRequested: "cpu=192,mem=64000M,gres/gpu=8",
			CPUs:          ptr.To(int32(1)),
		}
		cpu, cpuOK, mem, memOK := jobAllocatedResources(logger, job)
		assert.True(t, cpuOK)
		assert.Equal(t, float64(192), cpu)
		assert.True(t, memOK)
		assert.Equal(t, float64(64000)*1024*1024, mem)
	})

	t.Run("TresAllocated wins over TresRequested", func(t *testing.T) {
		job := slurmapi.Job{
			TresAllocated: "cpu=4,mem=8192M",
			TresRequested: "cpu=192,mem=64000M",
		}
		cpu, cpuOK, mem, memOK := jobAllocatedResources(logger, job)
		assert.True(t, cpuOK)
		assert.Equal(t, float64(4), cpu)
		assert.True(t, memOK)
		assert.Equal(t, float64(8192)*1024*1024, mem)
	})

	t.Run("TresRequested fills only the side that's missing", func(t *testing.T) {
		// Allocated TRES has CPU but no memory; Requested fills only the memory side.
		job := slurmapi.Job{
			TresAllocated: "cpu=4",
			TresRequested: "cpu=192,mem=8192M",
		}
		cpu, cpuOK, mem, memOK := jobAllocatedResources(logger, job)
		assert.True(t, cpuOK)
		assert.Equal(t, float64(4), cpu)
		assert.True(t, memOK)
		assert.Equal(t, float64(8192)*1024*1024, mem)
	})
}
