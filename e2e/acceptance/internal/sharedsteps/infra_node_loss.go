package sharedsteps

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cucumber/godog"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	infraNodeLossProbeInterval = 5 * time.Second
	// infraNodeLossProbeTimeout bounds one probe attempt with kubectl exec; the remote command gets
	// infraNodeLossRemoteProbeSeconds, so a command hung on a hard NFS mount is killed on the login node too.
	infraNodeLossProbeTimeout       = 30 * time.Second
	infraNodeLossRemoteProbeSeconds = 20

	// infraNodeLossRecoveryTimeout bounds node replacement, disk re-attachment and Pod restarts after the
	// deletion. On the dev cluster every component recovered within 10 minutes: replacement nodes became
	// Ready after 4-5 minutes and network disks attached to them after 7-8 minutes.
	infraNodeLossRecoveryTimeout = 20 * time.Minute
	// infraNodeLossServiceTimeout bounds how long accounting or login may stay unavailable after the
	// deletion. Both returned within 10 minutes on the dev cluster.
	infraNodeLossServiceTimeout = 15 * time.Minute
	// infraNodeLossFailoverTimeout bounds login failures while another login Pod stays Ready:
	// PodGC removes the Pods of a deleted node within about a minute.
	infraNodeLossFailoverTimeout = 3 * time.Minute
	// infraNodeLossPodGCSlack covers the time from the deletion to PodGC stopping the old controller.
	infraNodeLossPodGCSlack     = 5 * time.Minute
	infraNodeLossHealthyTimeout = 5 * time.Minute
	infraNodeLossCleanupMinimum = 5 * time.Minute
	infraNodeLossReadTimeout    = 2 * time.Minute

	infraNodeLossJobTimeout    = 5 * time.Minute
	infraNodeLossJobCount      = 4
	infraNodeLossSurvivorLimit = time.Hour
	// Without an explicit memory request a job gets the whole memory of its worker, and the scenario's
	// jobs could not share the reserved worker.
	infraNodeLossJobMemory = "--mem=128M"
	infraNodeLossJobName   = "infra-node-loss"
	// infraNodeLossHomeProbe runs through `sudo -iu`, whose login shell on the login node would expand
	// any '$' before srun starts, so it names the home directory literally. The workers share the file,
	// so one worker's rm must not fail another's.
	infraNodeLossHomeFile  = sshTestUserHome + "/.infra-node-loss"
	infraNodeLossHomeProbe = "echo ok >" + infraNodeLossHomeFile + " && rm -f " + infraNodeLossHomeFile

	infraNodeLossSystemNodes = 2

	infraNodeLossControllerProbe = "controller"
	infraNodeLossLoginProbe      = "login"
	infraNodeLossAccountingProbe = "accounting"

	infraNodeLossManagerSelector = "control-plane=controller-manager"
	kruiseSystemNamespace        = "kruise-system"
	mariaDBOperatorNamespace     = "mariadb-operator-system"
	// Worker Pods and StatefulSets carry slurm.nebius.ai/worker=true. Workers are covered by reservations,
	// and a powered-down worker is no infrastructure failure.
	workerSelector    = "slurm.nebius.ai/worker=true"
	nonWorkerSelector = "slurm.nebius.ai/worker!=true"
)

// infraNodeLossNamespaces hold the infrastructure workloads that must be healthy before and after a node loss.
var infraNodeLossNamespaces = []string{
	framework.SoperatorNamespace,
	framework.SoperatorSystemNamespace,
	kruiseSystemNamespace,
	nfsServerNamespace,
	mariaDBOperatorNamespace,
}

type infraComponent string

const (
	infraSystem     infraComponent = "system"
	infraController infraComponent = "controller"
	infraAccounting infraComponent = "accounting"
	infraNFS        infraComponent = "NFS"
	infraLogin      infraComponent = "login"
)

// InfraNodeLoss deletes the Kubernetes nodes of infrastructure components with kubectl delete node and
// checks that the cluster replaces them and recovers without manual intervention. The VMs keep running
// until MK8s replaces them, and their kubelets never register the deleted nodes again.
type InfraNodeLoss struct {
	loginWorkload
	slurm    *framework.SlurmClient
	selector *framework.WorkerSelector

	workers  []framework.WorkerInfo
	probes   map[string]*availabilityProbe
	producer *srunProducer
	survivor framework.SbatchJob
	deletion *infraNodeDeletion
}

type infraNodeDeletion struct {
	component infraComponent
	nodes     []string
	nodeUIDs  map[string]types.UID
	groupID   string
	// groupSize is the number of Ready nodes in the node group before the deletion.
	groupSize int
	// pods are the component Pods on the deleted nodes; recovery requires all of them to be gone.
	pods []infraPodRef
	// failover is set when another login Pod stays Ready on a node that is not deleted.
	failover bool

	at          time.Time
	removedAt   time.Time
	recoveredAt time.Time
}

type infraPodRef struct {
	Namespace string
	Name      string
	UID       types.UID
	Node      string
}

func (r infraPodRef) String() string {
	return r.Namespace + "/" + r.Name + "@" + r.Node
}

func NewInfraNodeLoss(
	info *framework.ClusterInfo,
	runtime framework.Runtime,
	slurm *framework.SlurmClient,
	kubectl *framework.KubectlClient,
	selector *framework.WorkerSelector,
) *InfraNodeLoss {
	return &InfraNodeLoss{
		loginWorkload: loginWorkload{info: info, runtime: runtime, kubectl: kubectl},
		slurm:         slurm,
		selector:      selector,
		probes:        map[string]*availabilityProbe{},
	}
}

func (s *InfraNodeLoss) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^the infrastructure node groups are healthy$`, s.infrastructureIsHealthy)
	sc.Step(`^a worker is reserved for infrastructure node loss jobs$`, func(ctx context.Context) (context.Context, error) {
		return s.reserveWorkers(ctx, false)
	})
	sc.Step(`^all workers are reserved for infrastructure node loss jobs$`, func(ctx context.Context) (context.Context, error) {
		return s.reserveWorkers(ctx, true)
	})
	sc.Step(`^home directories are served by the in-cluster NFS server$`, s.homeIsServedByInClusterNFS)
	sc.Step(`^a test user can log in$`, s.testUserCanLogIn)
	sc.Step(`^Slurm controller and login availability is probed$`, s.probeControllerAndLogin)
	sc.Step(`^Slurm controller availability is probed$`, s.probeController)
	sc.Step(`^Slurm accounting availability is probed$`, s.probeAccounting)
	sc.Step(`^login of the test user is probed$`, s.probeLogin)
	sc.Step(`^short srun jobs are started one after another$`, s.startShortSrunJobs)
	sc.Step(`^a long Slurm job is running on the reserved worker$`, s.startSurvivorJob)

	sc.Step(`^two system nodes are deleted from Kubernetes at once$`, s.deleteNodesOf(infraSystem))
	sc.Step(`^the controller node is deleted from Kubernetes$`, s.deleteNodesOf(infraController))
	sc.Step(`^the accounting node is deleted from Kubernetes$`, s.deleteNodesOf(infraAccounting))
	sc.Step(`^the NFS server node is deleted from Kubernetes$`, s.deleteNodesOf(infraNFS))
	sc.Step(`^the node of a login pod is deleted from Kubernetes$`, s.deleteNodesOf(infraLogin))

	sc.Step(`^the (system|controller|accounting|NFS|login) node group recovers$`, s.nodeGroupRecovers)
	sc.Step(`^several Slurm jobs complete$`, s.severalJobsComplete)
	sc.Step(`^short srun jobs failed for at most (\d+) minutes? while the system nodes were replaced$`, s.shortSrunJobsFailedAtMost)
	sc.Step(`^the Slurm controller and login were unavailable for at most (\d+) minutes?$`, s.controllerAndLoginUnavailableAtMost)
	sc.Step(`^the Slurm controller answers again within (\d+) minutes of going down$`, s.controllerAnswersAgainWithin)
	sc.Step(`^the long Slurm job is still running$`, s.survivorIsStillRunning)
	sc.Step(`^Slurm accounting becomes reachable again$`, s.accountingBecomesReachableAgain)
	sc.Step(`^every short srun job succeeded$`, s.everyShortSrunJobSucceeded)
	sc.Step(`^Slurm accounting records every short srun job$`, s.accountingRecordsEveryShortSrunJob)
	sc.Step(`^the test user can log in again$`, s.testUserCanLogInAgain)
	sc.Step(`^the test user's home directory is writable from every reserved worker$`, s.homeIsWritableFromReservedWorkers)
}

// CleanupAndReset stops the background load, saves what it measured and waits for the node group of
// deleted nodes to recover, so later scenarios start on a healthy cluster. Reservation finalization
// cancels the scenario's jobs afterwards.
func (s *InfraNodeLoss) CleanupAndReset(ctx context.Context) {
	s.producer.stop()
	for _, name := range slices.Sorted(maps.Keys(s.probes)) {
		s.probes[name].stop()
	}
	if d := s.deletion; d != nil && d.recoveredAt.IsZero() {
		timeout := max(time.Until(d.at.Add(infraNodeLossRecoveryTimeout)), infraNodeLossCleanupMinimum)
		name := fmt.Sprintf("recover %s node group %s after deleting nodes %s", d.component, d.groupID, strings.Join(d.nodes, ","))
		runRequiredCleanupPhase(ctx, s.runtime, name, timeout, func(ctx context.Context) error {
			if !s.nodesMayBeDeleted(ctx) {
				return nil
			}
			return s.waitForRecovery(ctx, timeout)
		})
	}
	s.writeArtifacts(ctx)
	cancelUnreservedJob(ctx, s.runtime, s.slurm, s.survivor.ID, infraNodeLossJobTimeout)
	*s = *NewInfraNodeLoss(s.info, s.runtime, s.slurm, s.kubectl, s.selector)
}

func (s *InfraNodeLoss) infrastructureIsHealthy(ctx context.Context) error {
	return s.runtime.WaitFor(ctx, "healthy infrastructure workloads", infraNodeLossHealthyTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			problems, err := s.infraHealthProblems(waitCtx, nil)
			if err != nil {
				return false, err
			}
			if len(problems) > 0 {
				return false, fmt.Errorf("check infrastructure health: %s", strings.Join(problems, "; "))
			}
			return true, nil
		})
}

func (s *InfraNodeLoss) reserveWorkers(ctx context.Context, all bool) (context.Context, error) {
	ctx = withDisruptiveReservation(ctx, "infrastructure node loss")
	var err error
	if all {
		s.workers, err = s.selector.AcquireAllPoweredUp(ctx, "")
	} else {
		s.workers, err = s.selector.Acquire(ctx, framework.WorkerRequirements{Count: 1, Idle: true})
	}
	return ctx, err
}

// homeIsServedByInClusterNFS skips only when no NFS server is deployed or /home is not on it: a deployed
// server that does not run is a broken environment. The server is checked first, because reading a hard
// NFS mount of a dead server hangs.
func (s *InfraNodeLoss) homeIsServedByInClusterNFS(ctx context.Context) error {
	servers, err := s.nfsServerPods(ctx)
	if err != nil {
		return err
	}
	if len(servers) == 0 {
		s.runtime.Logf("Skipping infrastructure node loss: no NFS server Pod with claim %s/%s", nfsServerNamespace, nfsServerClaimName)
		return godog.ErrSkip
	}
	for _, pod := range servers {
		if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || !kubeobjects.PodReady(pod) {
			return fmt.Errorf("check NFS server Pod %s/%s: phase=%s, Ready=%t, terminating=%t",
				pod.Namespace, pod.Name, pod.Status.Phase, kubeobjects.PodReady(pod), pod.DeletionTimestamp != nil)
		}
	}
	output, err := s.runtime.Jail().RunWithDefaultRetry(ctx, "findmnt -n -o FSTYPE --target /home")
	if err != nil {
		return fmt.Errorf("read the file system type of /home: %w", err)
	}
	if fsType := strings.TrimSpace(output); !strings.HasPrefix(fsType, "nfs") {
		s.runtime.Logf("Skipping infrastructure node loss: /home is on %q, not on the in-cluster NFS server", fsType)
		return godog.ErrSkip
	}
	return nil
}

func (s *InfraNodeLoss) testUserCanLogIn(ctx context.Context) error {
	if err := ensureSSHTestUser(ctx, s.runtime, sshTestUserName); err != nil {
		return err
	}
	attemptCtx, cancel := context.WithTimeout(ctx, infraNodeLossProbeTimeout)
	defer cancel()
	return s.loginCheck()(attemptCtx)
}

func (s *InfraNodeLoss) probeControllerAndLogin(ctx context.Context) error {
	if err := ensureSSHTestUser(ctx, s.runtime, sshTestUserName); err != nil {
		return err
	}
	if err := s.probeController(ctx); err != nil {
		return err
	}
	return s.probeLogin(ctx)
}

func (s *InfraNodeLoss) probeController(ctx context.Context) error {
	return s.startProbe(ctx, infraNodeLossControllerProbe, s.checkController)
}

func (s *InfraNodeLoss) probeAccounting(ctx context.Context) error {
	return s.startProbe(ctx, infraNodeLossAccountingProbe, s.checkAccounting)
}

func (s *InfraNodeLoss) probeLogin(ctx context.Context) error {
	return s.startProbe(ctx, infraNodeLossLoginProbe, s.loginCheck())
}

// startProbe requires the service to answer first: a probe that never succeeded measures no outage.
func (s *InfraNodeLoss) startProbe(ctx context.Context, name string, check func(context.Context) error) error {
	if s.probes[name] != nil {
		return fmt.Errorf("start the %s probe: it is already running", name)
	}
	attemptCtx, cancel := context.WithTimeout(ctx, infraNodeLossProbeTimeout)
	err := check(attemptCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("check %s availability before the node deletion: %w", name, err)
	}
	s.probes[name] = startAvailabilityProbe(ctx, name, infraNodeLossProbeInterval, infraNodeLossProbeTimeout, check)
	return nil
}

func (s *InfraNodeLoss) checkController(ctx context.Context) error {
	output, err := s.runtime.Jail().Run(ctx, fmt.Sprintf("timeout -s KILL %d scontrol ping", infraNodeLossRemoteProbeSeconds))
	if err != nil {
		return fmt.Errorf("scontrol ping: %s: %w", singleLine(output), err)
	}
	if !strings.Contains(output, " is UP") {
		return fmt.Errorf("scontrol ping: %s", singleLine(output))
	}
	return nil
}

func (s *InfraNodeLoss) checkAccounting(ctx context.Context) error {
	output, err := s.runtime.Jail().Run(ctx, fmt.Sprintf("timeout -s KILL %d %s", infraNodeLossRemoteProbeSeconds, accountingClusterQuery))
	if err != nil {
		return fmt.Errorf("query registered Slurm clusters: %s: %w", singleLine(output), err)
	}
	_, err = findAccountingCluster(output, s.info.SlurmClusterName)
	return err
}

// loginCheck logs in as the test user the way a user's shell on a login node starts: su into a login
// shell inside the jail, which enters the home directory. Attempts rotate over the Ready login Pods like
// connections through the login Service, so after a login node loss a later attempt reaches another Pod.
func (s *InfraNodeLoss) loginCheck() func(context.Context) error {
	var attempt int
	command := fmt.Sprintf("timeout -s KILL %d su - %s -c %s",
		infraNodeLossRemoteProbeSeconds, framework.ShellQuote(sshTestUserName), framework.ShellQuote(`test -w "$HOME"`))
	return func(ctx context.Context) error {
		pods, err := s.loginPods(ctx)
		if err != nil {
			return err
		}
		ready := readyPodNames(pods)
		if len(ready) == 0 {
			return fmt.Errorf("log in as %s: no Ready login Pod", sshTestUserName)
		}
		pod := ready[attempt%len(ready)]
		attempt++
		output, err := s.runtime.Kubectl().Run(ctx,
			"exec", "-n", framework.SoperatorNamespace, pod, "-c", loginSSHDContainer, "--",
			"chroot", "/mnt/jail", "bash", "-lc", command)
		if err != nil {
			return fmt.Errorf("log in as %s on %s: %s: %w", sshTestUserName, pod, singleLine(output), err)
		}
		return nil
	}
}

func readyPodNames(pods []corev1.Pod) []string {
	var names []string
	for _, pod := range pods {
		if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning && kubeobjects.PodReady(pod) {
			names = append(names, pod.Name)
		}
	}
	slices.Sort(names)
	return names
}

func (s *InfraNodeLoss) startShortSrunJobs(ctx context.Context) error {
	if len(s.workers) == 0 {
		return fmt.Errorf("start short srun jobs: no worker is reserved")
	}
	s.producer = startSrunProducer(ctx, s.runtime, infraNodeLossJobName+"-srun")
	err := s.runtime.WaitFor(ctx, "first short srun jobs", infraNodeLossJobTimeout, infraNodeLossProbeInterval,
		func(context.Context) (bool, error) {
			attempts, err := s.producer.result()
			if err != nil {
				return false, &framework.PermanentError{Err: err}
			}
			return len(attempts) > 0, nil
		})
	if err != nil {
		return err
	}
	attempts, _ := s.producer.result()
	if failed := failedSrunAttempts(attempts); len(failed) > 0 {
		return fmt.Errorf("run short srun jobs before the node deletion: a job %s", describeSrunAttempt(failed[0]))
	}
	s.runtime.Logf("Infrastructure node loss: short srun jobs are running, %d done so far", len(attempts))
	return nil
}

func (s *InfraNodeLoss) startSurvivorJob(ctx context.Context) error {
	if len(s.workers) == 0 {
		return fmt.Errorf("start a long Slurm job: no worker is reserved")
	}
	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName: infraNodeLossJobName + "-survivor", Nodes: 1, Nodelist: []string{s.workers[0].Name},
		Args: []string{infraNodeLossJobMemory}, TimeLimit: infraNodeLossSurvivorLimit, Wrap: "sleep 3600",
	})
	if err != nil {
		return err
	}
	s.survivor = job
	if err := s.slurm.WaitForJobRunning(ctx, job.ID, infraNodeLossJobTimeout); err != nil {
		return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, job, err)
	}
	return nil
}

func (s *InfraNodeLoss) deleteNodesOf(component infraComponent) func(context.Context) error {
	return func(ctx context.Context) error {
		if s.deletion != nil {
			return fmt.Errorf("delete %s nodes: the scenario already deleted nodes %v", component, s.deletion.nodes)
		}
		deletion, err := s.discoverDeletion(ctx, component)
		if err != nil {
			return err
		}
		// Record ownership before the request: a lost response may still have deleted the nodes.
		deletion.at = time.Now()
		s.deletion = &deletion
		args := append([]string{"delete", "node"}, deletion.nodes...)
		if _, err := s.runtime.Kubectl().Run(ctx, append(args, "--wait=false")...); err != nil {
			return fmt.Errorf("delete Kubernetes nodes %s: %w", strings.Join(deletion.nodes, ","), err)
		}
		var pods []string
		for _, pod := range deletion.pods {
			pods = append(pods, pod.String())
		}
		s.runtime.Logf("Infrastructure node loss: deleted %s nodes %s of node group %s (%d Ready nodes) at %s; Pods to be replaced: %s; login failover: %t",
			component, strings.Join(deletion.nodes, ","), deletion.groupID, deletion.groupSize,
			deletion.at.UTC().Format(time.RFC3339), strings.Join(pods, ", "), deletion.failover)
		return nil
	}
}

// discoverDeletion finds the nodes running component and skips when deleting them would not test a
// single infrastructure component that MK8s replaces.
func (s *InfraNodeLoss) discoverDeletion(ctx context.Context, component infraComponent) (infraNodeDeletion, error) {
	pods, err := s.infraPods(ctx)
	if err != nil {
		return infraNodeDeletion{}, err
	}
	deletion := infraNodeDeletion{component: component}
	var groupNodes []corev1.Node
	switch component {
	case infraSystem:
		managers := pods[infraSystem]
		if len(managers) == 0 {
			return deletion, fmt.Errorf("find the Soperator and Kruise managers: no running Pod with %s", infraNodeLossManagerSelector)
		}
		if deletion.groupID, err = s.nodeGroupOf(ctx, []string{managers[0].Spec.NodeName}); err != nil {
			return deletion, err
		}
		if groupNodes, err = s.groupNodes(ctx, deletion.groupID); err != nil {
			return deletion, err
		}
		busy := nodesOfOtherComponents(pods, infraSystem)
		var names []string
		for _, node := range groupNodes {
			names = append(names, node.Name)
		}
		workers, err := s.workerHosts(ctx, names)
		if err != nil {
			return deletion, err
		}
		maps.Copy(busy, workers)
		var skip string
		deletion.nodes, skip = pickSystemNodes(managers, groupNodes, busy, infraNodeLossSystemNodes)
		if skip != "" {
			s.runtime.Logf("Skipping infrastructure node loss: %s", skip)
			return deletion, godog.ErrSkip
		}
	case infraLogin:
		deletion.nodes, deletion.failover = pickLoginNode(pods[infraLogin])
	default:
		deletion.nodes = podNodes(pods[component])
	}
	if len(deletion.nodes) == 0 {
		return deletion, fmt.Errorf("find the nodes of %s: no running %s Pod", component, component)
	}
	shared := otherComponentsOnNodes(pods, deletion.nodes, component)
	workers, err := s.workerHosts(ctx, deletion.nodes)
	if err != nil {
		return deletion, err
	}
	for _, node := range deletion.nodes {
		if worker, ok := workers[node]; ok {
			shared = append(shared, worker+" on "+node)
		}
	}
	if len(shared) > 0 {
		s.runtime.Logf("Skipping infrastructure node loss: deleting %s nodes %v would also take down %s",
			component, deletion.nodes, strings.Join(shared, ", "))
		return deletion, godog.ErrSkip
	}
	for _, pod := range pods[component] {
		if slices.Contains(deletion.nodes, pod.Spec.NodeName) {
			deletion.pods = append(deletion.pods, infraPodRef{Namespace: pod.Namespace, Name: pod.Name, UID: pod.UID, Node: pod.Spec.NodeName})
		}
	}
	groupID, err := s.nodeGroupOf(ctx, deletion.nodes)
	if err != nil {
		return deletion, err
	}
	if deletion.groupID != "" && groupID != deletion.groupID {
		return deletion, fmt.Errorf("select nodes to delete: nodes %v are in node group %s, expected %s", deletion.nodes, groupID, deletion.groupID)
	}
	deletion.groupID = groupID
	if groupNodes, err = s.groupNodes(ctx, groupID); err != nil {
		return deletion, err
	}
	deletion.nodeUIDs = map[string]types.UID{}
	var notReady []string
	for _, node := range groupNodes {
		if slices.Contains(deletion.nodes, node.Name) {
			deletion.nodeUIDs[node.Name] = node.UID
		}
		if !k8sNodeReady(node) || node.DeletionTimestamp != nil {
			notReady = append(notReady, node.Name)
		}
	}
	if len(notReady) > 0 {
		return deletion, fmt.Errorf("check node group %s before the deletion: nodes %s are not Ready", groupID, strings.Join(notReady, ","))
	}
	if len(deletion.nodeUIDs) != len(deletion.nodes) {
		return deletion, fmt.Errorf("check node group %s before the deletion: nodes %v are not all listed", groupID, deletion.nodes)
	}
	deletion.groupSize = len(groupNodes)
	return deletion, nil
}

// infraPods lists the running Pods of every infrastructure component. Manager Pods come in a fixed
// order: the Soperator manager first, then Kruise.
func (s *InfraNodeLoss) infraPods(ctx context.Context) (map[infraComponent][]corev1.Pod, error) {
	queries := []struct {
		component infraComponent
		namespace string
		selector  string
	}{
		{infraSystem, framework.SoperatorSystemNamespace, infraNodeLossManagerSelector},
		{infraSystem, kruiseSystemNamespace, infraNodeLossManagerSelector},
		{infraController, framework.SoperatorNamespace, slurmComponentSelector(s.info.SlurmClusterName, string(infraController))},
		{infraAccounting, framework.SoperatorNamespace, slurmComponentSelector(s.info.SlurmClusterName, string(infraAccounting))},
		{infraLogin, framework.SoperatorNamespace, s.loginSelector()},
	}
	pods := map[infraComponent][]corev1.Pod{}
	for _, query := range queries {
		var list corev1.PodList
		if err := s.kubectl.GetJSON(ctx, &list, "get", "pods", "-n", query.namespace, "-l", query.selector, "-o", "json"); err != nil {
			return nil, fmt.Errorf("list %s Pods in %s: %w", query.component, query.namespace, err)
		}
		pods[query.component] = append(pods[query.component], activePods(list.Items)...)
	}
	servers, err := s.nfsServerPods(ctx)
	if err != nil {
		return nil, err
	}
	pods[infraNFS] = activePods(servers)
	return pods, nil
}

// nfsServerPods lists the Pods of the in-cluster NFS server in every phase.
func (s *InfraNodeLoss) nfsServerPods(ctx context.Context) ([]corev1.Pod, error) {
	var list corev1.PodList
	if err := s.kubectl.GetJSON(ctx, &list, "get", "pods", "-n", nfsServerNamespace, "-o", "json"); err != nil {
		return nil, fmt.Errorf("list NFS server Pods in %s: %w", nfsServerNamespace, err)
	}
	var servers []corev1.Pod
	for _, pod := range list.Items {
		if podUsesClaim(pod, nfsServerClaimName) {
			servers = append(servers, pod)
		}
	}
	return servers, nil
}

func activePods(pods []corev1.Pod) []corev1.Pod {
	var active []corev1.Pod
	for _, pod := range pods {
		if activePod(pod) {
			active = append(active, pod)
		}
	}
	return active
}

func activePod(pod corev1.Pod) bool {
	return pod.DeletionTimestamp == nil && pod.Spec.NodeName != "" &&
		pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed
}

func podUsesClaim(pod corev1.Pod, claim string) bool {
	return slices.ContainsFunc(pod.Spec.Volumes, func(volume corev1.Volume) bool {
		return volume.PersistentVolumeClaim != nil && volume.PersistentVolumeClaim.ClaimName == claim
	})
}

func podNodes(pods []corev1.Pod) []string {
	var nodes []string
	for _, pod := range pods {
		if !slices.Contains(nodes, pod.Spec.NodeName) {
			nodes = append(nodes, pod.Spec.NodeName)
		}
	}
	return nodes
}

// pickLoginNode picks the node of the first Ready login Pod, which an exec into the login node
// also reaches first. Failover is possible when another login Pod is Ready on a different node.
func pickLoginNode(pods []corev1.Pod) (nodes []string, failover bool) {
	ready := readyPodNames(pods)
	if len(ready) == 0 {
		return nil, false
	}
	byName := make(map[string]corev1.Pod, len(pods))
	for _, pod := range pods {
		byName[pod.Name] = pod
	}
	node := byName[ready[0]].Spec.NodeName
	for _, name := range ready[1:] {
		if byName[name].Spec.NodeName != node {
			failover = true
		}
	}
	return []string{node}, failover
}

// pickSystemNodes picks the nodes of the Soperator manager and Kruise in the node group, then fills up
// with other nodes of the group to count. It returns a reason to skip when the group cannot lose count
// nodes without also losing another infrastructure component or every node.
func pickSystemNodes(managers []corev1.Pod, groupNodes []corev1.Node, busy map[string]string, count int) ([]string, string) {
	if len(groupNodes) <= count {
		return nil, fmt.Sprintf("the system node group has %d nodes, deleting %d would leave none", len(groupNodes), count)
	}
	inGroup := map[string]bool{}
	var names []string
	for _, node := range groupNodes {
		inGroup[node.Name] = true
		names = append(names, node.Name)
	}
	slices.Sort(names)
	var picked []string
	for _, pod := range managers {
		node := pod.Spec.NodeName
		if len(picked) == count || !inGroup[node] || slices.Contains(picked, node) {
			continue
		}
		if other, ok := busy[node]; ok {
			return nil, fmt.Sprintf("system node %s also runs %s", node, other)
		}
		picked = append(picked, node)
	}
	for _, node := range names {
		if len(picked) == count {
			break
		}
		if _, ok := busy[node]; !ok && !slices.Contains(picked, node) {
			picked = append(picked, node)
		}
	}
	if len(picked) < count {
		return nil, fmt.Sprintf("the system node group has only %d nodes without other infrastructure components, %d needed", len(picked), count)
	}
	return picked, ""
}

// nodesOfOtherComponents maps every node running a component other than except to a description of that Pod.
func nodesOfOtherComponents(pods map[infraComponent][]corev1.Pod, except infraComponent) map[string]string {
	busy := map[string]string{}
	for _, component := range slices.Sorted(maps.Keys(pods)) {
		if component == except {
			continue
		}
		for _, pod := range pods[component] {
			if _, ok := busy[pod.Spec.NodeName]; !ok {
				busy[pod.Spec.NodeName] = fmt.Sprintf("%s Pod %s/%s", component, pod.Namespace, pod.Name)
			}
		}
	}
	return busy
}

func otherComponentsOnNodes(pods map[infraComponent][]corev1.Pod, nodes []string, component infraComponent) []string {
	busy := nodesOfOtherComponents(pods, component)
	var shared []string
	for _, node := range nodes {
		if other, ok := busy[node]; ok {
			shared = append(shared, other+" on "+node)
		}
	}
	return shared
}

// workerHosts maps every given node that runs a worker Pod to that Pod. Deleting such a node would
// take down a worker outside the scenario's reservation.
func (s *InfraNodeLoss) workerHosts(ctx context.Context, nodes []string) (map[string]string, error) {
	hosts := map[string]string{}
	for _, node := range nodes {
		var pods corev1.PodList
		if err := s.kubectl.GetJSON(ctx, &pods, "get", "pods", "-n", framework.SoperatorNamespace,
			"-l", workerSelector, "--field-selector", "spec.nodeName="+node, "-o", "json"); err != nil {
			return nil, fmt.Errorf("list worker Pods on node %s: %w", node, err)
		}
		if active := activePods(pods.Items); len(active) > 0 {
			hosts[node] = "worker Pod " + active[0].Namespace + "/" + active[0].Name
		}
	}
	return hosts, nil
}

// nodeGroupOf skips nodes outside MK8s node groups: nothing would replace them.
func (s *InfraNodeLoss) nodeGroupOf(ctx context.Context, names []string) (string, error) {
	var group string
	for _, name := range names {
		node, present, err := s.kubectl.NodeIfPresent(ctx, name)
		if err != nil {
			return "", err
		}
		if !present {
			return "", fmt.Errorf("read Kubernetes node %s before the deletion: it is gone", name)
		}
		id := node.Labels[mk8sNodeGroupLabel]
		if id == "" {
			s.runtime.Logf("Skipping infrastructure node loss: node %s has no %s label, so no node group would replace it", name, mk8sNodeGroupLabel)
			return "", godog.ErrSkip
		}
		if group != "" && id != group {
			s.runtime.Logf("Skipping infrastructure node loss: nodes %v belong to different node groups", names)
			return "", godog.ErrSkip
		}
		group = id
	}
	return group, nil
}

func (s *InfraNodeLoss) groupNodes(ctx context.Context, groupID string) ([]corev1.Node, error) {
	var nodes corev1.NodeList
	if err := s.kubectl.GetJSON(ctx, &nodes, "get", "nodes", "-l", mk8sNodeGroupLabel+"="+groupID, "-o", "json"); err != nil {
		return nil, fmt.Errorf("list nodes of node group %s: %w", groupID, err)
	}
	return nodes.Items, nil
}

// replacementNodeCount counts the Ready nodes of the group that the scenario did not delete. A node that
// registered again under a deleted node's name has a new UID and counts.
func replacementNodeCount(nodes []corev1.Node, deleted map[string]types.UID) int {
	var count int
	for _, node := range nodes {
		if uid, ok := deleted[node.Name]; ok && uid == node.UID {
			continue
		}
		if node.DeletionTimestamp == nil && k8sNodeReady(node) {
			count++
		}
	}
	return count
}

// goneNodeNames lists the deleted nodes that did not register again under a new UID.
// Pods still bound to them are stale.
func goneNodeNames(nodes []corev1.Node, deleted map[string]types.UID) []string {
	var gone []string
	for name, uid := range deleted {
		if !slices.ContainsFunc(nodes, func(node corev1.Node) bool { return node.Name == name && node.UID != uid }) {
			gone = append(gone, name)
		}
	}
	slices.Sort(gone)
	return gone
}

func (s *InfraNodeLoss) nodeGroupRecovers(ctx context.Context, component string) error {
	d := s.deletion
	if d == nil {
		return fmt.Errorf("wait for the %s node group: no nodes were deleted", component)
	}
	if string(d.component) != component {
		return fmt.Errorf("wait for the %s node group: the scenario deleted %s nodes", component, d.component)
	}
	return s.waitForRecovery(ctx, max(time.Until(d.at.Add(infraNodeLossRecoveryTimeout)), time.Minute))
}

func (s *InfraNodeLoss) waitForRecovery(ctx context.Context, timeout time.Duration) error {
	d := s.deletion
	description := fmt.Sprintf("%s node group %s and infrastructure workloads to recover", d.component, d.groupID)
	err := s.runtime.WaitFor(ctx, description, timeout, framework.DefaultPollInterval, func(waitCtx context.Context) (bool, error) {
		problems, err := s.recoveryProblems(waitCtx)
		if err != nil {
			return false, err
		}
		if len(problems) > 0 {
			return false, fmt.Errorf("check recovery: %s", strings.Join(problems, "; "))
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	d.recoveredAt = time.Now()
	s.runtime.Logf("Infrastructure node loss: %s nodes %s deleted at %s; old Pods removed after %s; node group and workloads recovered after %s",
		d.component, strings.Join(d.nodes, ","), d.at.UTC().Format(time.RFC3339),
		d.removedAt.Sub(d.at).Round(time.Second), d.recoveredAt.Sub(d.at).Round(time.Second))
	return nil
}

func (s *InfraNodeLoss) recoveryProblems(ctx context.Context) ([]string, error) {
	d := s.deletion
	var problems []string
	removed, err := s.oldPodsRemoved(ctx)
	if err != nil {
		return nil, err
	}
	if !removed {
		problems = append(problems, "old Pods still exist")
	}
	nodes, err := s.groupNodes(ctx, d.groupID)
	if err != nil {
		return nil, err
	}
	if ready := replacementNodeCount(nodes, d.nodeUIDs); ready < d.groupSize {
		problems = append(problems, fmt.Sprintf("node group %s has %d Ready replacement nodes, expected %d", d.groupID, ready, d.groupSize))
	}
	health, err := s.infraHealthProblems(ctx, goneNodeNames(nodes, d.nodeUIDs), d.groupID)
	if err != nil {
		return nil, err
	}
	return append(problems, health...), nil
}

// oldPodsRemoved records when the last component Pod of the deleted nodes was gone. A Pod of a
// StatefulSet comes back under the same name, so the UID tells the old Pod from its replacement.
func (s *InfraNodeLoss) oldPodsRemoved(ctx context.Context) (bool, error) {
	d := s.deletion
	if !d.removedAt.IsZero() {
		return true, nil
	}
	for _, ref := range d.pods {
		pod, present, err := s.kubectl.PodIfPresent(ctx, ref.Namespace, ref.Name)
		if err != nil {
			return false, err
		}
		if present && pod.UID == ref.UID {
			return false, nil
		}
	}
	d.removedAt = time.Now()
	return true, nil
}

// nodesMayBeDeleted retries reading the nodes. When they still cannot be read, it assumes they were
// deleted, so cleanup still waits for recovery.
func (s *InfraNodeLoss) nodesMayBeDeleted(ctx context.Context) bool {
	var deleted bool
	err := s.runtime.WaitFor(ctx, "read the nodes deleted by the scenario", infraNodeLossReadTimeout, infraNodeLossProbeInterval,
		func(waitCtx context.Context) (bool, error) {
			var err error
			deleted, err = s.nodesWereDeleted(waitCtx)
			return err == nil, err
		})
	if err != nil {
		s.runtime.Logf("Cleanup: %v; waiting for the node group to recover anyway", err)
		return true
	}
	return deleted
}

// nodesWereDeleted tells a deletion that never happened from one whose response was lost.
func (s *InfraNodeLoss) nodesWereDeleted(ctx context.Context) (bool, error) {
	for _, name := range s.deletion.nodes {
		node, present, err := s.kubectl.NodeIfPresent(ctx, name)
		if err != nil {
			return false, err
		}
		if !present || node.UID != s.deletion.nodeUIDs[name] {
			return true, nil
		}
	}
	s.runtime.Logf("Cleanup: nodes %v still exist, nothing to recover", s.deletion.nodes)
	return false, nil
}

// infraWorkload decodes the readiness of Deployments and both apps and Kruise StatefulSets. DaemonSets
// also count worker hosts, so their Pods are checked instead.
type infraWorkload struct {
	Kind     string            `json:"kind"`
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		Replicas *int32 `json:"replicas"`
	} `json:"spec"`
	Status struct {
		ReadyReplicas     int32 `json:"readyReplicas"`
		AvailableReplicas int32 `json:"availableReplicas"`
	} `json:"status"`
}

type infraWorkloadList struct {
	Items []infraWorkload `json:"items"`
}

// infraHealthProblems checks the workloads of the infrastructure namespaces, and their Pods on the nodes of
// infrastructure node groups. Pods on worker hosts, such as DaemonSet Pods, are left out: a worker host
// failure is no infrastructure failure. Pods still bound to gone nodes are always reported.
func (s *InfraNodeLoss) infraHealthProblems(ctx context.Context, goneNodes []string, groups ...string) ([]string, error) {
	hosts, err := s.infraHosts(ctx, groups)
	if err != nil {
		return nil, err
	}
	for _, node := range goneNodes {
		hosts[node] = true
	}
	var problems []string
	for _, namespace := range infraNodeLossNamespaces {
		var pods corev1.PodList
		if err := s.kubectl.GetJSON(ctx, &pods, "get", "pods", "-n", namespace, "-l", nonWorkerSelector, "-o", "json"); err != nil {
			return nil, fmt.Errorf("list Pods in %s: %w", namespace, err)
		}
		for _, pod := range pods.Items {
			if !infraHealthPod(pod, hosts) {
				continue
			}
			if problem := infraPodProblem(pod, goneNodes); problem != "" {
				problems = append(problems, problem)
			}
		}
		var workloads infraWorkloadList
		if err := s.kubectl.GetJSON(ctx, &workloads, "get", "deployments.apps,statefulsets.apps,"+kruiseStatefulSetResource,
			"-n", namespace, "-l", nonWorkerSelector, "-o", "json"); err != nil {
			return nil, fmt.Errorf("list workloads in %s: %w", namespace, err)
		}
		for _, workload := range workloads.Items {
			if problem := infraWorkloadProblem(workload); problem != "" {
				problems = append(problems, problem)
			}
		}
	}
	return problems, nil
}

// infraHosts returns the nodes of the given node groups and of the node groups that run infrastructure
// components. A node outside MK8s node groups counts on its own.
func (s *InfraNodeLoss) infraHosts(ctx context.Context, groups []string) (map[string]bool, error) {
	pods, err := s.infraPods(ctx)
	if err != nil {
		return nil, err
	}
	hosts := map[string]bool{}
	groupSet := map[string]bool{}
	for _, group := range groups {
		groupSet[group] = true
	}
	for _, component := range slices.Sorted(maps.Keys(pods)) {
		for _, name := range podNodes(pods[component]) {
			if hosts[name] {
				continue
			}
			hosts[name] = true
			node, present, err := s.kubectl.NodeIfPresent(ctx, name)
			if err != nil {
				return nil, err
			}
			if group := node.Labels[mk8sNodeGroupLabel]; present && group != "" {
				groupSet[group] = true
			}
		}
	}
	if len(groupSet) == 0 {
		return hosts, nil
	}
	var nodes corev1.NodeList
	selector := fmt.Sprintf("%s in (%s)", mk8sNodeGroupLabel, strings.Join(slices.Sorted(maps.Keys(groupSet)), ","))
	if err := s.kubectl.GetJSON(ctx, &nodes, "get", "nodes", "-l", selector, "-o", "json"); err != nil {
		return nil, fmt.Errorf("list nodes of infrastructure node groups: %w", err)
	}
	for _, node := range nodes.Items {
		hosts[node.Name] = true
	}
	return hosts, nil
}

// infraHealthPod selects the Pods whose health matters: unscheduled ones and ones on infrastructure hosts.
// Job Pods come and go with their Jobs.
func infraHealthPod(pod corev1.Pod, hosts map[string]bool) bool {
	if slices.ContainsFunc(pod.OwnerReferences, func(owner metav1.OwnerReference) bool { return owner.Kind == "Job" }) {
		return false
	}
	return pod.Spec.NodeName == "" || hosts[pod.Spec.NodeName]
}

// infraPodProblem ignores finished Pods. A Pod still bound to a gone node reports its last status,
// so it is unhealthy whatever that status says.
func infraPodProblem(pod corev1.Pod, goneNodes []string) string {
	if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return ""
	}
	name := pod.Namespace + "/" + pod.Name
	switch {
	case slices.Contains(goneNodes, pod.Spec.NodeName):
		return fmt.Sprintf("Pod %s is still bound to deleted node %s", name, pod.Spec.NodeName)
	case pod.DeletionTimestamp != nil:
		return fmt.Sprintf("Pod %s is terminating", name)
	case pod.Status.Phase != corev1.PodRunning || !kubeobjects.PodReady(pod):
		return fmt.Sprintf("Pod %s is %s and not Ready on node %q", name, pod.Status.Phase, pod.Spec.NodeName)
	}
	return ""
}

func infraWorkloadProblem(workload infraWorkload) string {
	want := int32(1)
	if workload.Spec.Replicas != nil {
		want = *workload.Spec.Replicas
	}
	name := workload.Kind + " " + workload.Metadata.Namespace + "/" + workload.Metadata.Name
	switch workload.Kind {
	case "Deployment":
		if workload.Status.AvailableReplicas < want {
			return fmt.Sprintf("%s has %d of %d replicas available", name, workload.Status.AvailableReplicas, want)
		}
	case "StatefulSet":
		if workload.Status.ReadyReplicas < want {
			return fmt.Sprintf("%s has %d of %d replicas Ready", name, workload.Status.ReadyReplicas, want)
		}
	}
	return ""
}

// waitForService waits until probe succeeds with an attempt that started after the old Pods were gone,
// so a success of an attempt that still reached the old Pod does not count. It fails as soon as an
// outage exceeds outageLimit, when the limit is set.
func (s *InfraNodeLoss) waitForService(ctx context.Context, probeName, service string, budget, outageLimit time.Duration) error {
	d, probe := s.deletion, s.probes[probeName]
	if d == nil || probe == nil {
		return fmt.Errorf("wait for %s: it is not probed or no nodes were deleted", service)
	}
	var answered availabilitySample
	timeout := max(time.Until(d.at.Add(budget)), time.Minute)
	err := s.runtime.WaitFor(ctx, service+" to answer after the old Pods are removed", timeout, infraNodeLossProbeInterval,
		func(waitCtx context.Context) (bool, error) {
			if err := checkOutageLimit(service, probe.Samples(), outageLimit, time.Now()); err != nil {
				return false, &framework.PermanentError{Err: err}
			}
			removed, err := s.oldPodsRemoved(waitCtx)
			if err != nil {
				return false, err
			}
			if !removed {
				return false, fmt.Errorf("check the old Pods of the deleted nodes: they still exist")
			}
			samples := probe.Samples()
			if sample, ok := firstSuccessSince(samples, d.removedAt); ok {
				answered = sample
				return true, nil
			}
			last := "no attempt yet"
			if len(samples) > 0 {
				last = samples[len(samples)-1].Err
			}
			return false, fmt.Errorf("check %s: no answer since the old Pods were removed at %s; last error: %s",
				service, d.removedAt.UTC().Format(time.RFC3339), last)
		})
	if err != nil {
		return err
	}
	samples := probe.Samples()
	if err := checkOutageLimit(service, samples, outageLimit, time.Now()); err != nil {
		return err
	}
	summary := "never unavailable"
	if outage, ok := longestAvailabilityOutage(availabilityOutages(samples), time.Now()); ok {
		summary = describeAvailabilityOutage(outage, time.Now())
	}
	s.runtime.Logf("Infrastructure node loss: %s answered %s after the deletion; longest outage: %s",
		service, answered.Start.Sub(d.at).Round(time.Second), summary)
	return nil
}

// checkOutageLimit treats a zero limit as no limit.
func checkOutageLimit(service string, samples []availabilitySample, limit time.Duration, now time.Time) error {
	if limit <= 0 {
		return nil
	}
	return checkLongestOutage(service, samples, limit, now)
}

// checkLongestOutage fails on any failed attempt when limit is zero: every outage lasts longer than that.
func checkLongestOutage(service string, samples []availabilitySample, limit time.Duration, now time.Time) error {
	outage, ok := longestAvailabilityOutage(availabilityOutages(samples), now)
	if ok && outage.Duration(now) > limit {
		return fmt.Errorf("check the %s outage: %s, longer than %s", service, describeAvailabilityOutage(outage, now), limit)
	}
	return nil
}

func (s *InfraNodeLoss) controllerAnswersAgainWithin(ctx context.Context, minutes int) error {
	limit := time.Duration(minutes) * time.Minute
	return s.waitForService(ctx, infraNodeLossControllerProbe, "the Slurm controller", limit+infraNodeLossPodGCSlack, limit)
}

func (s *InfraNodeLoss) accountingBecomesReachableAgain(ctx context.Context) error {
	return s.waitForService(ctx, infraNodeLossAccountingProbe, "Slurm accounting", infraNodeLossServiceTimeout, 0)
}

// testUserCanLogInAgain allows a short outage only while another login Pod stays Ready.
func (s *InfraNodeLoss) testUserCanLogInAgain(ctx context.Context) error {
	budget := infraNodeLossServiceTimeout
	if s.deletion != nil && s.deletion.failover {
		budget = infraNodeLossFailoverTimeout
	}
	return s.waitForService(ctx, infraNodeLossLoginProbe, "login as "+sshTestUserName, budget, 0)
}

func (s *InfraNodeLoss) controllerAndLoginUnavailableAtMost(_ context.Context, minutes int) error {
	limit := time.Duration(minutes) * time.Minute
	var problems []error
	for _, name := range []string{infraNodeLossControllerProbe, infraNodeLossLoginProbe} {
		probe := s.probes[name]
		if probe == nil {
			return fmt.Errorf("check %s availability: it is not probed", name)
		}
		samples := probe.Samples()
		if len(samples) == 0 {
			return fmt.Errorf("check %s availability: the probe has no results", name)
		}
		if err := checkLongestOutage(name, samples, limit, time.Now()); err != nil {
			problems = append(problems, err)
			continue
		}
		outages := availabilityOutages(samples)
		s.runtime.Logf("Infrastructure node loss: %s answered %d of %d attempts, %d short outages",
			name, len(samples)-failedAvailabilityAttempts(samples), len(samples), len(outages))
	}
	return errors.Join(problems...)
}

func failedAvailabilityAttempts(samples []availabilitySample) int {
	var failed int
	for _, sample := range samples {
		if !sample.OK() {
			failed++
		}
	}
	return failed
}

func (s *InfraNodeLoss) severalJobsComplete(ctx context.Context) error {
	if len(s.workers) == 0 {
		return fmt.Errorf("run Slurm jobs: no worker is reserved")
	}
	var jobs []framework.SbatchJob
	for i := range infraNodeLossJobCount {
		job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
			JobName: fmt.Sprintf("%s-%d", infraNodeLossJobName, i), Nodes: 1, Nodelist: []string{s.workers[0].Name},
			Args: []string{infraNodeLossJobMemory}, TimeLimit: infraNodeLossJobTimeout, Wrap: "hostname",
		})
		if err != nil {
			return err
		}
		jobs = append(jobs, job)
	}
	var problems []error
	for _, job := range jobs {
		problems = append(problems, framework.WaitForJobSucceeded(ctx, s.runtime, s.slurm, job, infraNodeLossJobTimeout))
	}
	if err := errors.Join(problems...); err != nil {
		return err
	}
	s.runtime.Logf("Infrastructure node loss: %d Slurm jobs completed on %s", len(jobs), s.workers[0].Name)
	return nil
}

func (s *InfraNodeLoss) survivorIsStillRunning(ctx context.Context) error {
	if s.survivor.IsZero() {
		return fmt.Errorf("check the long Slurm job: it was not started")
	}
	if err := s.slurm.AssertJobRunningWithoutRestarts(ctx, s.survivor.ID); err != nil {
		return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, s.survivor, err)
	}
	return nil
}

func (s *InfraNodeLoss) homeIsWritableFromReservedWorkers(ctx context.Context) error {
	names := framework.WorkerNames(s.workers)
	if len(names) == 0 {
		return fmt.Errorf("write home directories: no worker is reserved")
	}
	jobCtx, cancel := context.WithTimeout(ctx, infraNodeLossJobTimeout)
	defer cancel()
	// One task per listed worker: srun succeeds only when every worker wrote the file.
	if _, err := s.slurm.RunSlurm(jobCtx, "srun", framework.SlurmCommandOptions{
		Nodelist: names, Nodes: len(names), TimeLimit: infraNodeLossJobTimeout, RunAsUser: sshTestUserName,
		Args: []string{"--ntasks-per-node=1", infraNodeLossJobMemory},
	}, "bash", "-c", infraNodeLossHomeProbe); err != nil {
		return fmt.Errorf("write the home directory of %s on workers %s: %w", sshTestUserName, strings.Join(names, ","), err)
	}
	s.runtime.Logf("Infrastructure node loss: %s wrote its home directory on workers %s", sshTestUserName, strings.Join(names, ","))
	return nil
}

func (s *InfraNodeLoss) writeArtifacts(ctx context.Context) {
	artifacts, ok := framework.ScenarioArtifacts(ctx)
	if !ok || (len(s.probes) == 0 && s.producer == nil && s.deletion == nil) {
		return
	}
	var problems []error
	for name, probe := range s.probes {
		problems = append(problems, artifacts.WriteRunnerFile("infra-node-loss-probe-"+name+".csv", availabilitySamplesCSV(probe.Samples())))
	}
	if s.producer != nil {
		attempts, _ := s.producer.result()
		problems = append(problems, artifacts.WriteRunnerFile("infra-node-loss-srun.csv", srunAttemptsCSV(attempts)))
	}
	problems = append(problems, artifacts.WriteRunnerFile("infra-node-loss-timeline.txt", s.timeline(time.Now())))
	if err := errors.Join(problems...); err != nil {
		s.runtime.Logf("Cleanup: write infrastructure node loss artifacts: %v", err)
	}
}

func (s *InfraNodeLoss) timeline(now time.Time) string {
	var b strings.Builder
	if d := s.deletion; d != nil {
		fmt.Fprintf(&b, "component: %s\nnode group: %s (%d Ready nodes before)\ndeleted nodes: %s\ndeleted at: %s\n",
			d.component, d.groupID, d.groupSize, strings.Join(d.nodes, ","), d.at.UTC().Format(time.RFC3339))
		for _, pod := range d.pods {
			fmt.Fprintf(&b, "old Pod: %s uid=%s\n", pod, pod.UID)
		}
		if !d.removedAt.IsZero() {
			fmt.Fprintf(&b, "old Pods removed after: %s\n", d.removedAt.Sub(d.at).Round(time.Second))
		}
		if !d.recoveredAt.IsZero() {
			fmt.Fprintf(&b, "recovered after: %s\n", d.recoveredAt.Sub(d.at).Round(time.Second))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.probes)) {
		samples := s.probes[name].Samples()
		outages := availabilityOutages(samples)
		fmt.Fprintf(&b, "probe %s: %d attempts, %d failed, %d outages\n", name, len(samples), failedAvailabilityAttempts(samples), len(outages))
		for _, outage := range outages {
			fmt.Fprintf(&b, "  %s\n", describeAvailabilityOutage(outage, now))
		}
	}
	return b.String()
}
