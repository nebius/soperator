package sharedsteps

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cucumber/godog"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	// Keep these expectations in sync with provisioning in internal/e2e/values.go
	// in the Soperator repository; this module is also used independently.
	loginAutoscalingInitialSize          = int32(2)
	loginAutoscalingMaxReplicas          = int32(3)
	loginAutoscalingTargetCPU            = int32(10)
	loginAutoscalingTimeout              = 10 * time.Minute
	loginAutoscalingCleanupTimeout       = 30 * time.Minute
	loginAutoscalingObservationPeriod    = 15 * time.Second
	loginAutoscalingObservationPoll      = 3 * time.Second
	loginAutoscalingPressurePercent      = int64(30)
	loginAutoscalingMaxPressureProcesses = int32(16)
	loginAutoscalingPressurePIDFile      = "/tmp/soperator-acceptance-login-autoscaling.pids"
	loginAutoscalingHPAResource          = "horizontalpodautoscalers.autoscaling"
	loginAutoscalingSSHDContainer        = "sshd"
	loginAutoscalingInstanceLabel        = "app.kubernetes.io/instance"
	loginAutoscalingComponentLabel       = "app.kubernetes.io/component"
	loginAutoscalingComponentLabelValue  = "login"
)

type LoginAutoscaling struct {
	info    *framework.ClusterInfo
	runtime framework.Runtime
	kubectl *framework.KubectlClient

	initialConfigCaptured bool
	initialSize           int32
	initialHelmValues     map[string]any
	statefulSetName       string
	maxReplicas           int32
	pressurePods          []string
	scaledPods            map[string]string
}

func NewLoginAutoscaling(
	info *framework.ClusterInfo,
	runtime framework.Runtime,
	kubectl *framework.KubectlClient,
) *LoginAutoscaling {
	return &LoginAutoscaling{
		info:    info,
		runtime: runtime,
		kubectl: kubectl,
	}
}

func (s *LoginAutoscaling) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^login autoscaling is configured but disabled$`, s.selectReadyLoginWorkload)
	sc.Step(`^login autoscaling is enabled through Helm values$`, s.enableLoginAutoscaling)
	sc.Step(`^the login workload remains at its minimum replica count without pressure$`, s.checkLoginDoesNotScaleWithoutPressure)
	sc.Step(`^CPU pressure is created on the login pods$`, s.createLoginCPUPressure)
	sc.Step(`^the login workload scales to its autoscaling maximum$`, s.waitForLoginScaleUp)
	sc.Step(`^CPU pressure is removed from the login pods$`, s.removeLoginCPUPressure)
	sc.Step(`^the login workload does not scale down automatically$`, s.checkLoginDoesNotScaleDown)
	sc.Step(`^the fixed login size is changed through Helm values$`, s.changeFixedLoginSize)
	sc.Step(`^the autoscaled login pods are preserved without recreation$`, s.checkAutoscaledLoginPodsPreserved)
	sc.Step(`^login autoscaling is disabled through Helm values$`, s.disableLoginAutoscaling)
	sc.Step(`^the login workload scales down to the fixed size$`, s.waitForLoginScaleDown)
}

func (s *LoginAutoscaling) CleanupAndReset(ctx context.Context) {
	cleanupCtx, cancel := context.WithTimeout(ctx, loginAutoscalingCleanupTimeout)
	defer cancel()

	if err := s.removeLoginCPUPressure(cleanupCtx); err != nil {
		s.runtime.Logf("Cleanup: remove login CPU pressure: %v", err)
	}
	if s.initialConfigCaptured {
		if err := s.restoreInitialLoginConfig(cleanupCtx); err != nil {
			s.runtime.Logf("Cleanup: restore initial login configuration: %v", err)
		}
	}

	s.initialConfigCaptured = false
	s.initialSize = 0
	s.initialHelmValues = nil
	s.statefulSetName = ""
	s.maxReplicas = 0
	s.pressurePods = nil
	s.scaledPods = nil
}

func (s *LoginAutoscaling) selectReadyLoginWorkload(ctx context.Context) error {
	s.initialSize = loginAutoscalingInitialSize
	s.maxReplicas = loginAutoscalingMaxReplicas

	release, exists, err := s.loginHelmRelease(ctx, loginAutoscalingParentRelease)
	if err != nil {
		return err
	}
	if !exists {
		s.runtime.Logf("Login autoscaling: HelmRelease %s/%s is absent, skipping scenario",
			clusterCreationHelmNamespace, loginAutoscalingParentRelease)
		return godog.ErrSkip
	}

	var cluster kubeobjects.LoginAutoscalingCluster
	if err = s.kubectl.GetJSON(ctx, &cluster, "get", "slurmcluster", s.info.SlurmClusterName,
		"-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
		return fmt.Errorf("read provisioned login autoscaling: %w", err)
	}

	if err = s.validateLoginAutoscalingConfig(cluster, s.initialSize, false); err != nil {
		s.runtime.Logf("Login autoscaling: SlurmCluster %s/%s lacks the test settings, skipping scenario: %v",
			framework.SoperatorNamespace, s.info.SlurmClusterName, err)

		return godog.ErrSkip
	}

	if err := loginHelmReleaseReady(release); err != nil {
		return err
	}

	s.initialHelmValues = release.Spec.Values

	statefulSet, err := s.loginStatefulSet(ctx)
	if err != nil {
		return err
	}

	s.statefulSetName = statefulSet.Metadata.Name

	if err := s.waitForReadyLoginReplicas(ctx, s.initialSize); err != nil {
		return err
	}
	return s.waitForLoginHPARemoval(ctx)
}

func (s *LoginAutoscaling) enableLoginAutoscaling(ctx context.Context) error {
	// Capture cleanup responsibility before a patch can apply and then report an error.
	s.initialConfigCaptured = true
	if err := s.updateLoginHelmValues(ctx, s.initialSize, true, false); err != nil {
		return err
	}

	return s.waitForLoginHPA(ctx)
}

func (s *LoginAutoscaling) checkLoginDoesNotScaleWithoutPressure(ctx context.Context) error {
	if err := s.waitForReadyLoginReplicas(ctx, s.initialSize); err != nil {
		return err
	}
	pods, err := s.loginPods(ctx)
	if err != nil {
		return err
	}
	return s.observePodSnapshot(ctx, snapshotPods(pods), loginAutoscalingObservationPeriod)
}

func (s *LoginAutoscaling) waitForLoginHPA(ctx context.Context) error {
	return s.runtime.WaitFor(ctx, "login HPA with configured bounds and SSHD CPU target",
		loginAutoscalingTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			hpa, exists, err := s.loginHPA(waitCtx)
			if err != nil {
				return false, err
			}
			if !exists {
				return false, fmt.Errorf("login HPA %s does not exist", s.statefulSetName)
			}
			if hpa.Spec.MinReplicas == nil || *hpa.Spec.MinReplicas != s.initialSize || hpa.Spec.MaxReplicas != s.maxReplicas {
				return false, fmt.Errorf("login HPA bounds min=%v max=%d, expected min=%d max=%d",
					replicaValue(hpa.Spec.MinReplicas), hpa.Spec.MaxReplicas, s.initialSize, s.maxReplicas)
			}
			if slices.ContainsFunc(hpa.Spec.Metrics, func(metric autoscalingv2.MetricSpec) bool {
				cpu := metric.ContainerResource
				return metric.Type == autoscalingv2.ContainerResourceMetricSourceType && cpu != nil &&
					cpu.Container == loginAutoscalingSSHDContainer && cpu.Name == corev1.ResourceCPU &&
					cpu.Target.Type == autoscalingv2.UtilizationMetricType && cpu.Target.AverageUtilization != nil &&
					*cpu.Target.AverageUtilization == loginAutoscalingTargetCPU
			}) {
				return true, nil
			}
			return false, fmt.Errorf("login HPA has no SSHD CPU utilization target of %d", loginAutoscalingTargetCPU)
		},
	)
}

func (s *LoginAutoscaling) createLoginCPUPressure(ctx context.Context) error {
	pods, err := s.loginPods(ctx)
	if err != nil {
		return err
	}
	if int32(len(pods)) != s.initialSize {
		return fmt.Errorf("found %d login pods before pressure, expected %d", len(pods), s.initialSize)
	}

	for _, pod := range pods {
		processes, err := loginPressureProcessCount(pod)
		if err != nil {
			return err
		}
		script := fmt.Sprintf(
			`pid_file=%s; if [ -f "$pid_file" ]; then for pid in $(cat "$pid_file"); do kill "$pid" 2>/dev/null || true; done; fi; : > "$pid_file"; i=0; while [ "$i" -lt %d ]; do sh -c 'trap "" HUP; while :; do :; done' >/dev/null 2>&1 & echo "$!" >> "$pid_file"; i=$((i + 1)); done`,
			framework.ShellQuote(loginAutoscalingPressurePIDFile),
			processes,
		)
		// Track the pod before exec so scenario cleanup retries removal even if exec reports a partial failure.
		s.pressurePods = append(s.pressurePods, pod.Name)
		if _, err := s.runtime.Kubectl().Run(ctx,
			"exec", "-n", framework.SoperatorNamespace, pod.Name,
			"-c", loginAutoscalingSSHDContainer, "--", "sh", "-c", script,
		); err != nil {
			return fmt.Errorf("create CPU pressure in login pod %s: %w", pod.Name, err)
		}
		s.runtime.Logf("Login autoscaling: started %d CPU pressure processes in pod %s", processes, pod.Name)
	}
	return nil
}

func (s *LoginAutoscaling) waitForLoginScaleUp(ctx context.Context) error {
	if err := s.waitForReadyLoginReplicas(ctx, s.maxReplicas); err != nil {
		return err
	}
	if err := s.runtime.WaitFor(ctx, "login HPA to report maximum desired replicas",
		loginAutoscalingTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			hpa, exists, err := s.loginHPA(waitCtx)
			if err != nil {
				return false, err
			}
			if !exists {
				return false, fmt.Errorf("login HPA %s does not exist", s.statefulSetName)
			}
			if hpa.Status.DesiredReplicas != s.maxReplicas || hpa.Status.CurrentReplicas != s.maxReplicas {
				return false, fmt.Errorf("login HPA current=%d desired=%d, expected %d",
					hpa.Status.CurrentReplicas, hpa.Status.DesiredReplicas, s.maxReplicas)
			}
			return true, nil
		},
	); err != nil {
		return err
	}
	pods, err := s.loginPods(ctx)
	if err != nil {
		return err
	}
	s.scaledPods = snapshotPods(pods)
	return nil
}

func (s *LoginAutoscaling) removeLoginCPUPressure(ctx context.Context) error {
	var problems []string
	var remainingPods []string
	for _, podName := range s.pressurePods {
		script := fmt.Sprintf(
			`pid_file=%s; if [ -f "$pid_file" ]; then for pid in $(cat "$pid_file"); do kill "$pid" 2>/dev/null || true; done; rm -f "$pid_file"; fi`,
			framework.ShellQuote(loginAutoscalingPressurePIDFile),
		)
		if _, err := s.runtime.Kubectl().Run(ctx,
			"exec", "-n", framework.SoperatorNamespace, podName,
			"-c", loginAutoscalingSSHDContainer, "--", "sh", "-c", script,
		); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", podName, err))
			remainingPods = append(remainingPods, podName)
		}
	}
	s.pressurePods = remainingPods
	if len(problems) > 0 {
		return fmt.Errorf("remove CPU pressure from login pods: %s", strings.Join(problems, "; "))
	}
	return nil
}

func (s *LoginAutoscaling) checkLoginDoesNotScaleDown(ctx context.Context) error {
	if err := s.runtime.WaitFor(ctx, "login CPU utilization below the HPA target",
		loginAutoscalingTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			hpa, exists, err := s.loginHPA(waitCtx)
			if err != nil {
				return false, err
			}
			if !exists {
				return false, fmt.Errorf("login HPA %s does not exist", s.statefulSetName)
			}
			for _, metric := range hpa.Status.CurrentMetrics {
				if metric.Type != autoscalingv2.ContainerResourceMetricSourceType || metric.ContainerResource == nil ||
					metric.ContainerResource.Container != loginAutoscalingSSHDContainer ||
					metric.ContainerResource.Name != corev1.ResourceCPU {
					continue
				}
				utilization := metric.ContainerResource.Current.AverageUtilization
				if utilization == nil {
					return false, fmt.Errorf("login HPA has no current CPU utilization")
				}
				if *utilization >= loginAutoscalingTargetCPU {
					return false, fmt.Errorf("login HPA CPU utilization=%d, target=%d",
						*utilization, loginAutoscalingTargetCPU)
				}
				return true, nil
			}
			return false, fmt.Errorf("login HPA has no SSHD container CPU metric")
		},
	); err != nil {
		return err
	}
	return s.observePodSnapshot(ctx, s.scaledPods, loginAutoscalingObservationPeriod)
}

func (s *LoginAutoscaling) changeFixedLoginSize(ctx context.Context) error {
	return s.updateLoginHelmValues(ctx, 1, true, false)
}

func (s *LoginAutoscaling) checkAutoscaledLoginPodsPreserved(ctx context.Context) error {
	return s.observePodSnapshot(ctx, s.scaledPods, loginAutoscalingObservationPeriod)
}

func (s *LoginAutoscaling) disableLoginAutoscaling(ctx context.Context) error {
	return s.updateLoginHelmValues(ctx, 1, false, false)
}

func (s *LoginAutoscaling) waitForLoginScaleDown(ctx context.Context) error {
	if err := s.waitForLoginHPARemoval(ctx); err != nil {
		return err
	}
	return s.waitForReadyLoginReplicas(ctx, 1)
}

func (s *LoginAutoscaling) waitForLoginHPARemoval(ctx context.Context) error {
	return s.runtime.WaitFor(ctx, "login HPA removal",
		loginAutoscalingTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			_, exists, err := s.loginHPA(waitCtx)
			return !exists, err
		},
	)
}

func (s *LoginAutoscaling) waitForReadyLoginReplicas(ctx context.Context, expected int32) error {
	return s.runtime.WaitFor(ctx, fmt.Sprintf("%d ready login replicas", expected),
		loginAutoscalingTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			statefulSet, err := s.loginStatefulSet(waitCtx)
			if err != nil {
				return false, err
			}
			pods, err := s.loginPods(waitCtx)
			if err != nil {
				return false, err
			}
			if statefulSet.Spec.Replicas == nil || *statefulSet.Spec.Replicas != expected ||
				statefulSet.Status.ReadyReplicas != expected || int32(len(pods)) != expected {
				return false, fmt.Errorf("StatefulSet spec=%v ready=%d pods=%d, expected %d",
					replicaValue(statefulSet.Spec.Replicas), statefulSet.Status.ReadyReplicas, len(pods), expected)
			}
			for _, pod := range pods {
				if pod.Status.Phase != corev1.PodRunning || !kubeobjects.PodReady(pod) {
					return false, fmt.Errorf("login pod %s phase=%s ready=%t", pod.Name, pod.Status.Phase, kubeobjects.PodReady(pod))
				}
			}
			return true, nil
		},
	)
}

func (s *LoginAutoscaling) observePodSnapshot(ctx context.Context, expected map[string]string, duration time.Duration) error {
	if len(expected) == 0 {
		return fmt.Errorf("login pod snapshot is empty")
	}
	observationTimer := time.NewTimer(duration)
	defer observationTimer.Stop()
	ticker := time.NewTicker(loginAutoscalingObservationPoll)
	defer ticker.Stop()

	for {
		// Use the scenario context for the probe. The observation timer marks a
		// successful, unchanged interval; it must not cancel a final probe at the
		// timer boundary and turn successful observation into a test failure.
		pods, err := s.loginPods(ctx)
		if err != nil {
			return err
		}
		actual := snapshotPods(pods)
		if !maps.Equal(actual, expected) {
			return fmt.Errorf("login pods changed: got %v, expected %v", actual, expected)
		}
		for _, pod := range pods {
			if pod.Status.Phase != corev1.PodRunning || !kubeobjects.PodReady(pod) {
				return fmt.Errorf("login pod %s is not Running and Ready", pod.Name)
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-observationTimer.C:
			return nil
		case <-ticker.C:
		}
	}
}

func (s *LoginAutoscaling) loginStatefulSet(ctx context.Context) (kubeobjects.LoginStatefulSet, error) {
	var statefulSets kubeobjects.LoginStatefulSetList
	if err := s.kubectl.GetJSON(ctx, &statefulSets,
		"get", kruiseStatefulSetResource,
		"-n", framework.SoperatorNamespace,
		"-l", s.loginSelector(), "-o", "json",
	); err != nil {
		return kubeobjects.LoginStatefulSet{}, fmt.Errorf("list login StatefulSets: %w", err)
	}
	if len(statefulSets.Items) != 1 {
		return kubeobjects.LoginStatefulSet{}, fmt.Errorf("found %d login StatefulSets, expected 1", len(statefulSets.Items))
	}
	return statefulSets.Items[0], nil
}

func (s *LoginAutoscaling) loginPods(ctx context.Context) ([]corev1.Pod, error) {
	var pods corev1.PodList
	if err := s.kubectl.GetJSON(ctx, &pods,
		"get", "pods", "-n", framework.SoperatorNamespace,
		"-l", s.loginSelector(), "-o", "json",
	); err != nil {
		return nil, fmt.Errorf("list login pods: %w", err)
	}
	return pods.Items, nil
}

func (s *LoginAutoscaling) loginHPA(ctx context.Context) (autoscalingv2.HorizontalPodAutoscaler, bool, error) {
	var hpa autoscalingv2.HorizontalPodAutoscaler
	output, err := s.runtime.Kubectl().Run(ctx,
		"get", loginAutoscalingHPAResource, s.statefulSetName,
		"-n", framework.SoperatorNamespace, "--ignore-not-found", "-o", "json",
	)
	if err != nil {
		return hpa, false, fmt.Errorf("get login HPA: %w", err)
	}
	if strings.TrimSpace(output) == "" {
		return hpa, false, nil
	}
	if err := json.Unmarshal([]byte(output), &hpa); err != nil {
		return hpa, false, fmt.Errorf("decode login HPA: %w", err)
	}
	return hpa, true, nil
}

func (s *LoginAutoscaling) loginSelector() string {
	return fmt.Sprintf("%s=%s,%s=%s",
		loginAutoscalingInstanceLabel, s.info.SlurmClusterName,
		loginAutoscalingComponentLabel, loginAutoscalingComponentLabelValue,
	)
}

func (s *LoginAutoscaling) restoreInitialLoginConfig(ctx context.Context) error {
	if err := s.updateLoginHelmValues(ctx, s.initialSize, false, true); err != nil {
		return err
	}

	if err := s.waitForLoginHPARemoval(ctx); err != nil {
		return err
	}

	return s.waitForReadyLoginReplicas(ctx, s.initialSize)
}

func loginPressureProcessCount(pod corev1.Pod) (int32, error) {
	for _, container := range pod.Spec.Containers {
		if container.Name != loginAutoscalingSSHDContainer {
			continue
		}
		cpuRequest := container.Resources.Requests.Cpu().MilliValue()
		if cpuRequest < 1 {
			return 0, fmt.Errorf("login pod %s has no positive SSHD CPU request", pod.Name)
		}
		processes := int32((cpuRequest*loginAutoscalingPressurePercent + 100_000 - 1) / 100_000)
		if processes < 1 {
			processes = 1
		}
		if processes > loginAutoscalingMaxPressureProcesses {
			return 0, fmt.Errorf(
				"login pod %s requires %d pressure processes; refusing to exceed the safety limit of %d",
				pod.Name, processes, loginAutoscalingMaxPressureProcesses,
			)
		}
		return processes, nil
	}
	return 0, fmt.Errorf("login pod %s has no %s container", pod.Name, loginAutoscalingSSHDContainer)
}

func snapshotPods(pods []corev1.Pod) map[string]string {
	snapshot := make(map[string]string, len(pods))
	for _, pod := range pods {
		snapshot[pod.Name] = string(pod.UID)
	}
	return snapshot
}

func replicaValue(replicas *int32) any {
	if replicas == nil {
		return "<nil>"
	}
	return *replicas
}
