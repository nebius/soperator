package sharedsteps

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cucumber/godog"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	clusterCreationHelmNamespace    = "flux-system"
	clusterCreationSmokeJobTimeout  = 2 * time.Minute
	clusterCreationHCProgramTimeout = 3 * time.Minute
)

var cudaReleasePattern = regexp.MustCompile(`\brelease\s+([0-9]+\.[0-9]+)\b`)

type ClusterCreation struct {
	info                  *framework.ClusterInfo
	runtime               framework.Runtime
	kubectl               *framework.KubectlClient
	selector              *framework.WorkerSelector
	smokeWorkers          []framework.WorkerInfo
	expectedUbuntuVersion string
	expectedCUDAVersion   string
}

func NewClusterCreation(info *framework.ClusterInfo, runtime framework.Runtime, kubectl *framework.KubectlClient, selector *framework.WorkerSelector) *ClusterCreation {
	var expectedUbuntuVersion, expectedCUDAVersion string
	if info != nil {
		expectedUbuntuVersion = info.ExpectedUbuntuVersion
		expectedCUDAVersion = info.ExpectedCUDAVersion
	}
	return &ClusterCreation{
		info:                  info,
		runtime:               runtime,
		kubectl:               kubectl,
		selector:              selector,
		expectedUbuntuVersion: expectedUbuntuVersion,
		expectedCUDAVersion:   expectedCUDAVersion,
	}
}

func (s *ClusterCreation) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^all non-job pods in soperator are Running and Ready$`, s.checkPodsReady)
	sc.Step(`^all HelmReleases are Ready$`, s.checkHelmReleasesReady)
	sc.Step(`^all SlurmCluster CRs are available$`, s.checkSlurmClustersReady)
	sc.Step(`^all NodeSet CRs are ready$`, s.checkNodeSetsReady)
	sc.Step(`^main and hidden partitions are present and sane$`, s.checkPartitions)
	sc.Step(`^all Slurm nodes are healthy$`, s.checkSlurmNodeHealth)
	sc.Step(`^HealthCheckProgram outputs are healthy$`, s.checkHealthCheckProgramOutputs)
	sc.Step(`^no ActiveChecks are Failed or Error$`, s.checkActiveChecks)
	sc.Step(`^nebius user is present$`, s.checkNebiusUserPresent)
	sc.Step(`^soperatorchecks user is present and configured$`, s.checkSoperatorchecksUserPresentAndConfigured)
	sc.Step(`^login welcome output shows cluster information$`, s.checkWelcomeOutput)
	sc.Step(`^main partition smoke job succeeds$`, s.checkMainSmokeJob)
	sc.Step(`^hidden partition smoke job succeeds$`, s.checkHiddenSmokeJob)
	sc.Step(`^each discovered nodeset accepts a targeted smoke job$`, s.checkNodeSetSmokeJobs)
	sc.Step(`^user-configured node-local jail submounts have mode 777$`, s.checkNodeLocalJailSubmountPermissions)
	sc.Step(`^the Slurm jail reports the expected Ubuntu release$`, s.checkJailUbuntu)
	sc.Step(`^the Slurm jail reports the expected CUDA version$`, s.checkJailCUDA)
}

func (s *ClusterCreation) CleanupAndReset(ctx context.Context) { s.smokeWorkers = nil }

func (s *ClusterCreation) checkJailUbuntu(ctx context.Context) error {
	if s.expectedUbuntuVersion == "" {
		return fmt.Errorf("expected Ubuntu version is empty")
	}
	output, err := s.runtime.Jail().Run(ctx, "cat /etc/os-release")
	if err != nil {
		return fmt.Errorf("read /etc/os-release in the Slurm jail: %w", err)
	}
	return validateUbuntuRelease(output, s.expectedUbuntuVersion)
}

func validateUbuntuRelease(output, expected string) error {
	var id, version string
	for line := range strings.SplitSeq(output, "\n") {
		key, value, _ := strings.Cut(line, "=")
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		switch key {
		case "ID":
			id = value
		case "VERSION_ID":
			version = value
		}
	}
	if id != "ubuntu" || version != expected {
		return fmt.Errorf("expected Ubuntu %s in the Slurm jail, /etc/os-release reports ID=%q VERSION_ID=%q", expected, id, version)
	}
	return nil
}

func (s *ClusterCreation) checkJailCUDA(ctx context.Context) error {
	if s.expectedCUDAVersion == "" {
		return fmt.Errorf("expected CUDA version is empty")
	}
	cluster, err := s.kubectl.SlurmCluster(ctx, s.info.SlurmClusterName)
	if err != nil {
		return err
	}
	if err := validatePopulateJailCUDAImage(cluster.PopulateJailImage, s.expectedCUDAVersion); err != nil {
		return err
	}
	output, err := s.runtime.Jail().Run(ctx, "/usr/local/cuda/bin/nvcc --version")
	if err != nil {
		return fmt.Errorf("read CUDA compiler version in the Slurm jail: %w", err)
	}
	return validateCUDACompilerVersion(output, s.expectedCUDAVersion)
}

func validatePopulateJailCUDAImage(image, expected string) error {
	if !strings.Contains(image, "cuda"+expected) {
		return fmt.Errorf("expected populateJail image with CUDA %s, got %q", expected, image)
	}
	return nil
}

func validateCUDACompilerVersion(output, expected string) error {
	parts := strings.Split(expected, ".")
	if len(parts) < 2 {
		return fmt.Errorf("expected CUDA version %q must contain major and minor components", expected)
	}
	expectedRelease := strings.Join(parts[:2], ".")
	matches := cudaReleasePattern.FindStringSubmatch(output)
	if len(matches) != 2 {
		return fmt.Errorf("parse CUDA release from nvcc output: %q", strings.TrimSpace(output))
	}
	if matches[1] != expectedRelease {
		return fmt.Errorf("expected CUDA release %s in the Slurm jail, nvcc reports %s", expectedRelease, matches[1])
	}
	return nil
}

func (s *ClusterCreation) checkNodeLocalJailSubmountPermissions(ctx context.Context) error {
	pods, err := s.kubectl.WorkerPods(ctx)
	if err != nil {
		return fmt.Errorf("list worker pods: %w", err)
	}
	if len(pods) == 0 {
		return fmt.Errorf("no worker pods found")
	}
	nodeSets, err := s.kubectl.NodeSets(ctx, s.info.SlurmClusterName)
	if err != nil {
		return err
	}
	nodeSetsByName := make(map[string]framework.NodeSetInfo, len(nodeSets))
	for _, nodeSet := range nodeSets {
		nodeSetsByName[nodeSet.Name] = nodeSet
	}

	var problems []string
	loggedNoMount := make(map[string]bool, len(nodeSets))
	for _, pod := range pods {
		if !pod.Ready {
			problems = append(problems, fmt.Sprintf("%s is not Ready", pod.PodName))
			continue
		}
		nodeSet, ok := nodeSetsByName[pod.NodeSetName]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: NodeSet %q was not found", pod.SlurmNodeName, pod.NodeSetName))
			continue
		}
		paths, err := nodeLocalJailSubmountPaths(nodeSet.JailSubMounts, pod.HasLocalNVMe)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", pod.SlurmNodeName, err))
			continue
		}
		if len(paths) == 0 {
			if !loggedNoMount[nodeSet.Name] {
				s.runtime.Logf("Node-local jail submount permissions: NodeSet %s has no user-configured node-local jail submounts", nodeSet.Name)
				loggedNoMount[nodeSet.Name] = true
			}
			continue
		}
		worker := framework.WorkerInfo{Name: pod.SlurmNodeName}
		if _, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx, nodeLocalJailSubmountPermissionsCommand(paths)); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", pod.SlurmNodeName, err))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("check node-local jail submount permissions: %s", strings.Join(problems, "; "))
	}
	return nil
}

func nodeLocalJailSubmountPaths(mounts []framework.JailSubMountInfo, hasLocalNVMe bool) ([]string, error) {
	requiredByName := map[string]bool{framework.LocalDataVolumeName: true}
	if hasLocalNVMe {
		requiredByName[framework.LocalNVMeVolumeName] = true
	}

	var paths []string
	for _, mount := range mounts {
		if mount.Name == containerRuntimeSubmountName {
			continue
		}
		if !mount.UsesVolumeClaimTemplate && !requiredByName[mount.Name] {
			continue
		}
		if mount.ReadOnly {
			return nil, fmt.Errorf("node-local mount %s at %s is read-only", mount.Name, mount.MountPath)
		}
		mountPath, err := cleanAbsolutePath(mount.MountPath)
		if err != nil {
			return nil, fmt.Errorf("validate node-local mount %s: %w", mount.Name, err)
		}
		paths = append(paths, mountPath)
		delete(requiredByName, mount.Name)
	}
	if hasLocalNVMe && requiredByName[framework.LocalNVMeVolumeName] {
		return nil, fmt.Errorf("worker pod has %s volume but NodeSet has no %[1]s jail submount", framework.LocalNVMeVolumeName)
	}
	sort.Strings(paths)
	return paths, nil
}

func nodeLocalJailSubmountPermissionsCommand(paths []string) string {
	return fmt.Sprintf(`set -eu
check_mode() {
    path="$1"
    mode="$(stat -c '%%a' -- "$path")"
    if [ "$mode" != "777" ]; then
        echo "$path mode=$mode, expected 777" >&2
        return 1
    fi
}

for path in %s; do
    check_mode "$path"
done`, framework.ShellJoin(paths...))
}

func (s *ClusterCreation) checkPodsReady(ctx context.Context) error {
	var pods corev1.PodList
	if err := s.kubectl.GetJSON(ctx, &pods, "get", "pods", "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
		return fmt.Errorf("list pods: %w", err)
	}
	if len(pods.Items) == 0 {
		return fmt.Errorf("no pods found in namespace %s", framework.SoperatorNamespace)
	}

	var problems []string
	for _, pod := range pods.Items {
		if ownedByJob(pod) || pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		if pod.Status.Phase != corev1.PodRunning {
			problems = append(problems, fmt.Sprintf("%s phase=%s", pod.Name, pod.Status.Phase))
			continue
		}
		if !kubeobjects.PodReady(pod) {
			problems = append(problems, fmt.Sprintf("%s not Ready", pod.Name))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

func (s *ClusterCreation) checkHelmReleasesReady(ctx context.Context) error {
	var releases helmReleaseList
	if err := s.kubectl.GetJSON(ctx, &releases, "get", "helmreleases", "-n", clusterCreationHelmNamespace, "-o", "json"); err != nil {
		return fmt.Errorf("list HelmReleases: %w", err)
	}
	if len(releases.Items) == 0 {
		return fmt.Errorf("no HelmReleases found in namespace %s", clusterCreationHelmNamespace)
	}

	var problems []string
	for _, release := range releases.Items {
		ready := findMetaCondition(release.Status.Conditions, "Ready")
		if ready == nil || ready.Status != metav1.ConditionTrue {
			status := "<missing>"
			if ready != nil {
				status = string(ready.Status)
			}
			problems = append(problems, fmt.Sprintf("%s Ready=%s", release.Metadata.Name, status))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

func (s *ClusterCreation) checkSlurmClustersReady(ctx context.Context) error {
	var clusters kubeobjects.SlurmClusterList
	if err := s.kubectl.GetJSON(ctx, &clusters, "get", "slurmclusters", "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
		return fmt.Errorf("list SlurmClusters: %w", err)
	}
	if len(clusters.Items) == 0 {
		return fmt.Errorf("no SlurmClusters found")
	}

	var problems []string
	for _, cluster := range clusters.Items {
		if cluster.Status.Phase == nil || *cluster.Status.Phase != kubeobjects.SlurmClusterPhaseAvailable {
			phase := "<nil>"
			if cluster.Status.Phase != nil {
				phase = *cluster.Status.Phase
			}
			problems = append(problems, fmt.Sprintf("%s/%s phase=%s", cluster.Metadata.Namespace, cluster.Metadata.Name, phase))
			continue
		}

		required := []string{
			kubeobjects.SlurmClusterConditionControllersAvailable,
			kubeobjects.SlurmClusterConditionLoginAvailable,
			kubeobjects.SlurmClusterConditionSConfigControllerAvailable,
		}
		for _, conditionType := range required {
			condition := findMetaCondition(cluster.Status.Conditions, conditionType)
			if condition == nil || condition.Status != metav1.ConditionTrue {
				status := "<missing>"
				if condition != nil {
					status = string(condition.Status)
				}
				problems = append(problems, fmt.Sprintf("%s/%s %s=%s", cluster.Metadata.Namespace, cluster.Metadata.Name, conditionType, status))
			}
		}

		optional := []string{
			kubeobjects.SlurmClusterConditionCommonAvailable,
			kubeobjects.SlurmClusterConditionAccountingAvailable,
		}
		for _, conditionType := range optional {
			condition := findMetaCondition(cluster.Status.Conditions, conditionType)
			if condition != nil && condition.Status != metav1.ConditionTrue {
				problems = append(problems, fmt.Sprintf("%s/%s %s=%s", cluster.Metadata.Namespace, cluster.Metadata.Name, conditionType, condition.Status))
			}
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

// checkNodeSetsReady expects every active worker to run: all replicas of a static NodeSet, the powered-up
// workers of an ephemeral one.
func (s *ClusterCreation) checkNodeSetsReady(ctx context.Context) error {
	nodeSets, err := listClusterNodeSets(ctx, s.kubectl, s.info.SlurmClusterName)
	if err != nil {
		return err
	}
	if len(nodeSets) == 0 {
		return fmt.Errorf("no NodeSets found")
	}

	var problems []string
	for _, nodeSet := range nodeSets {
		active, err := activeNodeSetWorkerNames(ctx, s.kubectl, nodeSet)
		if err != nil {
			return err
		}
		if problem := nodeSetReadinessProblem(nodeSet, len(active)); problem != "" {
			problems = append(problems, fmt.Sprintf("%s/%s %s", nodeSet.Metadata.Namespace, nodeSet.Metadata.Name, problem))
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

func (s *ClusterCreation) checkPartitions(ctx context.Context) error {
	allPartitions, err := s.runtime.Controller().RunWithDefaultRetry(ctx, "scontrol show partitions --oneliner")
	if err != nil {
		return fmt.Errorf("show partitions: %w", err)
	}
	if _, err := s.runtime.Controller().RunWithDefaultRetry(ctx, "sinfo -Nel >/dev/null"); err != nil {
		return fmt.Errorf("sinfo -Nel: %w", err)
	}
	if !strings.Contains(allPartitions, "PartitionName="+framework.MainPartitionName) {
		return fmt.Errorf("partition %s is missing from scontrol output", framework.MainPartitionName)
	}
	if !strings.Contains(allPartitions, "PartitionName=hidden") {
		return fmt.Errorf("partition hidden is missing from scontrol output")
	}

	mainPartition, err := s.runtime.Controller().RunWithDefaultRetry(ctx, "scontrol show partition "+framework.MainPartitionName)
	if err != nil {
		return fmt.Errorf("show partition %s: %w", framework.MainPartitionName, err)
	}
	hiddenPartition, err := s.runtime.Controller().RunWithDefaultRetry(ctx, "scontrol show partition hidden")
	if err != nil {
		return fmt.Errorf("show partition hidden: %w", err)
	}

	var problems []string
	for _, expected := range []string{"Default=YES", "State=UP"} {
		if !strings.Contains(mainPartition, expected) {
			problems = append(problems, fmt.Sprintf("main missing %s", expected))
		}
	}
	for _, expected := range []string{"Hidden=YES", "State=UP"} {
		if !strings.Contains(hiddenPartition, expected) {
			problems = append(problems, fmt.Sprintf("hidden missing %s", expected))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

func (s *ClusterCreation) checkSlurmNodeHealth(ctx context.Context) error {
	nodesOutput, err := s.runtime.Controller().RunWithDefaultRetry(ctx, "scontrol show nodes --oneliner")
	if err != nil {
		return fmt.Errorf("show nodes: %w", err)
	}
	return validateSlurmNodeHealthOutput(nodesOutput)
}

func validateSlurmNodeHealthOutput(nodesOutput string) error {
	var unhealthy []string
	for line := range strings.SplitSeq(nodesOutput, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		nodeName := extractField(line, "NodeName")
		if nodeName == "" {
			return fmt.Errorf("parse Slurm node health: NodeName is missing from %q", line)
		}
		node := framework.ParseSlurmNodeInfo(nodeName, line)
		if node.State == "" {
			return fmt.Errorf("parse Slurm node health for %s: State is missing", nodeName)
		}
		if !node.IsHealthy() {
			unhealthy = append(unhealthy, fmt.Sprintf("%s state=%s", node.Name, node.State))
		}
	}

	if len(unhealthy) > 0 {
		sort.Strings(unhealthy)
		return fmt.Errorf("%s", strings.Join(unhealthy, "; "))
	}
	return nil
}

func (s *ClusterCreation) checkHealthCheckProgramOutputs(ctx context.Context) error {
	if err := assertHealthCheckProgramConfigured(ctx, s.runtime); err != nil {
		return err
	}
	workers, err := s.selector.Workers(ctx)
	if err != nil {
		return err
	}
	if len(workers) == 0 {
		return fmt.Errorf("no workers found for HealthCheckProgram output validation")
	}

	var outputs map[string]string
	if err := s.runtime.WaitFor(ctx, "HealthCheckProgram outputs healthy", clusterCreationHCProgramTimeout, framework.DefaultPollInterval, func(waitCtx context.Context) (bool, error) {
		next := make(map[string]string, len(workers))
		for _, worker := range workers {
			output, exists, err := readWorkerFileIfExists(waitCtx, s.runtime, worker, checkRunnerOutputPath(s.info.TargetSoperatorVersion, worker.Name, "hc_program"))
			if err != nil {
				return false, err
			}
			if !exists {
				return false, nil
			}
			if err := assertCheckRunnerHealthy(output); err != nil {
				return false, err
			}
			next[worker.Name] = output
		}
		outputs = next
		return true, nil
	}); err != nil {
		return err
	}

	var problems []string
	for worker, output := range outputs {
		if err := assertLoggedCheckOutputsExist(ctx, s.runtime, framework.WorkerInfo{Name: worker}, output); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", worker, err))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

func (s *ClusterCreation) checkActiveChecks(ctx context.Context) error {
	var checks kubeobjects.ActiveCheckList
	if err := s.kubectl.GetJSON(ctx, &checks, "get", "activechecks", "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
		return fmt.Errorf("list ActiveChecks: %w", err)
	}
	if len(checks.Items) == 0 {
		return fmt.Errorf("no ActiveChecks found")
	}

	var problems []string
	checkedCount := 0
	for _, check := range checks.Items {
		runAfterCreation := true
		if check.Spec.RunAfterCreation != nil {
			runAfterCreation = *check.Spec.RunAfterCreation
		}
		if !runAfterCreation {
			continue
		}
		checkedCount++

		checkType := check.Spec.CheckType
		if checkType == "" {
			checkType = kubeobjects.ActiveCheckTypeK8sJob
		}

		switch checkType {
		case kubeobjects.ActiveCheckTypeK8sJob:
			if check.Status.K8sJobsStatus.LastJobStatus == kubeobjects.ActiveCheckK8sJobStatusFailed {
				problems = append(problems, fmt.Sprintf("%s/%s k8s status=%s", check.Metadata.Namespace, check.Metadata.Name, check.Status.K8sJobsStatus.LastJobStatus))
			}
		case kubeobjects.ActiveCheckTypeSlurmJob:
			status := check.Status.SlurmJobsStatus.LastRunStatus
			// InProgress is valid here: the HelmRelease hook already gated the initial run,
			// and this status can belong to a later scheduled execution.
			if status == kubeobjects.ActiveCheckSlurmRunStatusFailed || status == kubeobjects.ActiveCheckSlurmRunStatusError {
				problems = append(problems, fmt.Sprintf("%s/%s slurm status=%s", check.Metadata.Namespace, check.Metadata.Name, status))
			}
		default:
			problems = append(problems, fmt.Sprintf("%s/%s unknown checkType=%s", check.Metadata.Namespace, check.Metadata.Name, checkType))
		}
	}

	if checkedCount == 0 {
		return fmt.Errorf("no runAfterCreation ActiveChecks found")
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

func (s *ClusterCreation) checkNebiusUserPresent(ctx context.Context) error {
	return s.checkJailUserHome(ctx, "nebius")
}

func (s *ClusterCreation) checkSoperatorchecksUserPresentAndConfigured(ctx context.Context) error {
	if err := s.checkJailUserHome(ctx, soperatorChecksUserName); err != nil {
		return err
	}

	key := "/opt/soperator-home/" + soperatorChecksUserName + "/.ssh/soperatorchecks_id_ecdsa"
	pub := key + ".pub"
	authorized := "/opt/soperator-home/" + soperatorChecksUserName + "/.ssh/authorized_keys"
	for _, path := range []string{key, pub, authorized} {
		if _, err := s.runtime.Jail().RunWithDefaultRetry(ctx, fmt.Sprintf("test -s %s", framework.ShellQuote(path))); err != nil {
			return fmt.Errorf("expected soperatorchecks SSH file %s to exist and be non-empty: %w", path, err)
		}
	}
	if _, err := s.runtime.Jail().RunWithDefaultRetry(ctx, fmt.Sprintf("grep -Fxf %s %s >/dev/null",
		framework.ShellQuote(pub),
		framework.ShellQuote(authorized),
	)); err != nil {
		return fmt.Errorf("soperatorchecks public key is not present in authorized_keys: %w", err)
	}
	return nil
}

func (s *ClusterCreation) checkJailUserHome(ctx context.Context, user string) error {
	home := "/opt/soperator-home/" + user
	if _, err := s.runtime.Jail().RunWithDefaultRetry(ctx, fmt.Sprintf("id %s >/dev/null && test -d %s",
		framework.ShellQuote(user),
		framework.ShellQuote(home),
	)); err != nil {
		return fmt.Errorf("check jail user %s with home %s: %w", user, home, err)
	}
	return nil
}

func (s *ClusterCreation) checkWelcomeOutput(ctx context.Context) error {
	if err := framework.AcquireLoginRead(ctx); err != nil {
		return err
	}
	podName, err := s.kubectl.ReadyWorkloadPodName(ctx, s.info.SlurmClusterName, "login")
	if err != nil {
		return fmt.Errorf("find Ready login pod: %w", err)
	}
	output, err := s.runtime.Kubectl().RunWithDefaultRetry(ctx,
		"exec", "-n", framework.SoperatorNamespace, podName, "--", "sh", "-lc",
		"/etc/update-motd.d/00-welcome && /etc/update-motd.d/20-slurm-stats")
	if err != nil {
		return fmt.Errorf("render welcome output: %w", err)
	}

	var problems []string
	for _, expected := range []string{
		"Welcome to Soperator cluster",
		"Slurm nodes:",
		"main",
	} {
		if !strings.Contains(output, expected) {
			problems = append(problems, fmt.Sprintf("missing %q", expected))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

func (s *ClusterCreation) prepareSmokeWorkers(ctx context.Context) error {
	if !framework.HasWorkerReservation(ctx) || len(s.smokeWorkers) > 0 {
		return nil
	}
	snapshot, err := s.selector.Snapshot(ctx)
	if err != nil {
		return err
	}
	if len(snapshot.Workers) == 0 {
		return fmt.Errorf("select partition smoke workers: no workers found")
	}
	if err := s.selector.Reserve(ctx, framework.WorkerRequirements{Count: len(snapshot.Workers), Names: framework.WorkerNames(snapshot.Workers)}); err != nil {
		return err
	}
	s.smokeWorkers = snapshot.Workers
	return nil
}

func (s *ClusterCreation) checkMainSmokeJob(ctx context.Context) error {
	return s.checkPartitionSmokeJob(ctx, "")
}

func (s *ClusterCreation) checkHiddenSmokeJob(ctx context.Context) error {
	return s.checkPartitionSmokeJob(ctx, "hidden")
}

func (s *ClusterCreation) checkPartitionSmokeJob(ctx context.Context, partition string) error {
	if err := s.prepareSmokeWorkers(ctx); err != nil {
		return err
	}
	options := framework.SlurmCommandOptions{Nodes: 1, TimeLimit: clusterCreationSmokeJobTimeout}
	label := "default"
	if partition != "" {
		options.Args = []string{"--partition=" + partition}
		label = partition
	}
	jobCtx, cancel := context.WithTimeout(ctx, clusterCreationSmokeJobTimeout)
	defer cancel()
	output, err := framework.NewSlurmClient(s.runtime).RunSlurm(jobCtx, "srun", options, "hostname")
	if err != nil {
		return fmt.Errorf("run srun on %s partition: %w", label, err)
	}
	if strings.TrimSpace(output) == "" {
		return fmt.Errorf("%s partition smoke job returned empty output", label)
	}
	return nil
}

func (s *ClusterCreation) checkNodeSetSmokeJobs(ctx context.Context) error {
	if err := s.prepareSmokeWorkers(ctx); err != nil {
		return err
	}
	snapshot, err := s.selector.Snapshot(ctx)
	if err != nil {
		return err
	}
	if len(snapshot.NodeSets) == 0 {
		s.runtime.Logf("cluster creation: no live nodesets configured, skipping per-nodeset smoke jobs")
		return nil
	}
	if err := snapshot.RequireAllWorkersUsable(); err != nil {
		return fmt.Errorf("validate workers for per-NodeSet smoke jobs: %w", err)
	}

	var problems []string
	for _, nodeSet := range snapshot.NodeSets {
		workers := append([]framework.WorkerInfo(nil), snapshot.WorkersByNodeSet[nodeSet.Name]...)
		if len(workers) == 0 {
			problems = append(problems, fmt.Sprintf("%s has no live workers", nodeSet.Name))
			continue
		}
		worker, ok := nodeSetSmokeWorker(workers)
		if !ok {
			problems = append(problems, fmt.Sprintf("%s has no usable workers", nodeSet.Name))
			continue
		}

		if err := framework.RunTargetedWorkerSmoke(ctx, s.runtime, worker); err != nil {
			problems = append(problems, fmt.Sprintf("%s worker %s smoke job failed: %v", nodeSet.Name, worker.Name, err))
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

// nodeSetSmokeWorker picks a usable worker, preferring a powered-up one so the smoke job does not wait for
// a power up. It reports false when no worker is usable.
func nodeSetSmokeWorker(workers []framework.WorkerInfo) (framework.WorkerInfo, bool) {
	var fallback []framework.WorkerInfo
	for _, worker := range workers {
		if !worker.IsUsable() {
			continue
		}
		if worker.SlurmNode.IsReadyForImmediateWork() {
			return worker, true
		}
		fallback = append(fallback, worker)
	}
	if len(fallback) == 0 {
		return framework.WorkerInfo{}, false
	}
	return fallback[0], true
}

func ownedByJob(pod corev1.Pod) bool {
	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "Job" {
			return true
		}
	}
	return false
}
