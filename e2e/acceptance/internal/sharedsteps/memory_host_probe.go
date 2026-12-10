package sharedsteps

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

func (s *MemoryIsolation) runHostProbe(ctx context.Context, probe string) (string, error) {
	if s.hostProbePod != "" {
		return s.runtime.Kubectl().Run(ctx, "exec", "-n", framework.SoperatorNamespace, s.hostProbePod,
			"-c", "probe", "--", "chroot", "/host", "nsenter", "-t", "1", "-m", "-u", "-i", "-n", "bash", "-c", probe)
	}
	root, err := memoryHostRoot(s.health.Pod)
	if err != nil {
		return "", err
	}
	command := "chroot " + framework.ShellQuote(root) + " nsenter -t 1 -m -u -i -n bash -c " + framework.ShellQuote(probe)
	return s.runtime.WorkerPod(s.pod).Run(ctx, command)
}

func (s *MemoryIsolation) prepareHostProbe(ctx context.Context) error {
	if _, err := memoryHostRoot(s.health.Pod); err == nil {
		return nil
	}
	if s.health.Pod.Spec.NodeName == "" {
		return fmt.Errorf("locate host for memory probe on worker %s", s.worker.Name)
	}
	var image string
	for _, container := range s.health.Pod.Spec.Containers {
		if container.Name == "slurmd" {
			image = container.Image
			break
		}
	}
	if image == "" {
		return fmt.Errorf("locate slurmd image for memory host probe on worker %s", s.worker.Name)
	}
	pod := corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "e2e-memory-host-" + strings.ToLower(rand.Text()),
			Namespace: framework.SoperatorNamespace,
		},
		Spec: corev1.PodSpec{
			NodeName:                      s.health.Pod.Spec.NodeName,
			HostPID:                       true,
			RestartPolicy:                 corev1.RestartPolicyNever,
			ActiveDeadlineSeconds:         ptr.To(int64(3600)),
			TerminationGracePeriodSeconds: ptr.To(int64(1)),
			AutomountServiceAccountToken:  ptr.To(false),
			ImagePullSecrets:              s.health.Pod.Spec.ImagePullSecrets,
			Containers: []corev1.Container{{
				Name: "probe", Image: image, ImagePullPolicy: corev1.PullIfNotPresent,
				Command:         []string{"sleep", "3600"},
				SecurityContext: &corev1.SecurityContext{Privileged: ptr.To(true), RunAsUser: ptr.To(int64(0))},
				VolumeMounts:    []corev1.VolumeMount{{Name: "host", MountPath: "/host", ReadOnly: true}},
			}},
			Volumes: []corev1.Volume{{Name: "host", VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/", Type: ptr.To(corev1.HostPathDirectory)},
			}}},
		},
	}
	manifest, err := json.MarshalIndent(pod, "", "  ")
	if err != nil {
		return fmt.Errorf("encode memory host probe pod: %w", err)
	}
	const filename = "memory-host-probe-pod.json"
	if err := s.artifacts.WriteRunnerFile(filename, string(manifest)+"\n"); err != nil {
		return err
	}
	// Retain ownership even if the API creates the pod but its response is lost.
	s.hostProbePod = pod.Name
	if s.report != nil {
		s.report["host_probe_pod"] = pod.Name
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := s.runtime.Kubectl().Run(ctx, "create", "-f", filepath.Join(s.artifacts.RunnerDir, filename)); err != nil {
		return fmt.Errorf("create memory host probe %s on node %s: %w", pod.Name, pod.Spec.NodeName, err)
	}
	return s.runtime.WaitFor(ctx, "memory host probe "+pod.Name+" ready", 2*time.Minute, time.Second,
		func(ctx context.Context) (bool, error) {
			var current corev1.Pod
			if err := s.kubectl.GetJSON(ctx, &current, "get", "pod", pod.Name, "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
				return false, err
			}
			if current.Status.Phase == corev1.PodFailed || current.Status.Phase == corev1.PodSucceeded {
				return false, &framework.PermanentError{Err: fmt.Errorf("start memory host probe %s: phase=%s status=%+v",
					pod.Name, current.Status.Phase, current.Status)}
			}
			if current.Status.Phase != corev1.PodRunning || !kubeobjects.PodReady(current) {
				return false, fmt.Errorf("wait for memory host probe %s on node %s: status=%+v", pod.Name, pod.Spec.NodeName, current.Status)
			}
			return true, nil
		})
}

func (s *MemoryIsolation) cleanupHostProbe(ctx context.Context) error {
	if s.hostProbePod == "" {
		return nil
	}
	if _, err := s.runtime.Kubectl().Run(ctx, "delete", "pod", s.hostProbePod, "-n", framework.SoperatorNamespace,
		"--ignore-not-found", "--wait=true", "--timeout=60s"); err != nil {
		return fmt.Errorf("delete memory host probe %s: %w", s.hostProbePod, err)
	}
	return nil
}
