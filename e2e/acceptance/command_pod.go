package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const commandPodRunLabel = "soperator-e2e-run"

// Reuse jail initialization from the deployed image without starting login
// services, in particular dockerd against the product login's mounted storage.
const commandPodStartup = `
set -eu
for entry in passwd group shadow gshadow; do
    ln -s "/mnt/jail/etc/$entry" "/etc/$entry"
done
chown -h 0:42 /etc/shadow /etc/gshadow
ln -s /mnt/jail/home /home
mkdir -p /mnt/jail/opt/soperator-home
ln -s /mnt/jail/opt/soperator-home /opt/soperator-home
rm -rf /etc/slurm
ln -s /mnt/jail/etc/slurm /etc/slurm
/opt/bin/slurm/complement_jail.py -j /mnt/jail -u /mnt/jail.upper
touch /run/soperator-acceptance-commands-ready
exec sleep infinity
`

// commandPod is shared across suites and remains available through scenario cleanup.
type commandPod struct {
	runtime framework.Runtime
	cluster string
	mu      sync.Mutex
	pod     *corev1.Pod
	ready   bool
}

func (p *commandPod) scope() framework.CommandScope {
	return framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
		name, err := p.ensure(ctx)
		if err != nil {
			return "", err
		}
		// A disconnected exec may already have submitted a job. Do not replay it.
		return p.runtime.Kubectl().Run(ctx, "exec", "-n", framework.SoperatorNamespace, name,
			"-c", "sshd", "--", "chroot", "/mnt/jail", "bash", "-lc", command)
	})
}

func (p *commandPod) ensure(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ready {
		return p.pod.Name, nil
	}
	if p.pod != nil {
		return "", fmt.Errorf("initialize acceptance command pod %s: previous initialization did not complete", p.pod.Name)
	}
	kubectl := framework.NewKubectlClient(p.runtime)
	name, err := kubectl.ReadyWorkloadPodName(ctx, p.cluster, "login")
	if err != nil {
		return "", err
	}
	var login corev1.Pod
	if err := kubectl.GetJSON(ctx, &login, "get", "pod", name, "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
		return "", err
	}
	p.pod, err = newCommandPod(login, "acceptance-command-"+string(uuid.NewUUID()))
	if err != nil {
		return "", err
	}
	if err := withPodFile(p.pod, func(file string) error {
		_, err := p.runtime.Kubectl().Run(ctx, "create", "-f", file)
		return err
	}); err != nil {
		return "", fmt.Errorf("create acceptance command pod %s: %w", p.pod.Name, err)
	}
	p.runtime.Logf("Created acceptance command pod %s for this run", p.pod.Name)
	if err := p.runtime.WaitFor(ctx, "acceptance command pod ready", 5*time.Minute, 2*time.Second,
		func(ctx context.Context) (bool, error) {
			var pod corev1.Pod
			if err := kubectl.GetJSON(ctx, &pod, "get", "pod", p.pod.Name, "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
				return false, err
			}
			if pod.DeletionTimestamp != nil || !kubeobjects.PodReady(pod) {
				return false, fmt.Errorf("command pod %s phase=%s ready=false", pod.Name, pod.Status.Phase)
			}
			_, err := p.runtime.Kubectl().Run(ctx, "exec", "-n", framework.SoperatorNamespace, pod.Name,
				"-c", "sshd", "--", "chroot", "/mnt/jail", "bash", "-lc", "test -S /run/munge/munge.socket.2 && command -v sbatch ssh >/dev/null")
			return err == nil, err
		}); err != nil {
		return "", err
	}
	p.ready = true
	return p.pod.Name, nil
}

func newCommandPod(login corev1.Pod, name string) (*corev1.Pod, error) {
	pod := &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: framework.SoperatorNamespace,
			Labels: map[string]string{commandPodRunLabel: name}}, Spec: *login.Spec.DeepCopy()}
	// Keep the source host so resolved per-Pod PVCs can be mounted on the same node.
	pod.Spec.Hostname, pod.Spec.Subdomain = "", ""
	pod.Spec.ReadinessGates = nil
	pod.Spec.SchedulingGates = nil
	// Keep the deployed jail setup, Munge and optional SSSD, but no product sidecars.
	keep := func(c corev1.Container) bool { return c.Name == "sshd" || c.Name == "munge" || c.Name == "sssd" }
	pod.Spec.Containers = slices.DeleteFunc(pod.Spec.Containers, func(c corev1.Container) bool { return !keep(c) })
	pod.Spec.InitContainers = slices.DeleteFunc(pod.Spec.InitContainers, func(c corev1.Container) bool { return !keep(c) })
	pod.Spec.EphemeralContainers = nil
	sshd := slices.IndexFunc(pod.Spec.Containers, func(c corev1.Container) bool { return c.Name == "sshd" })
	if sshd < 0 {
		return nil, fmt.Errorf("prepare acceptance command pod: login pod %s has no sshd container", login.Name)
	}
	client := &pod.Spec.Containers[sshd]
	client.Command = []string{"bash", "-ec", commandPodStartup}
	client.Args, client.Ports, client.Lifecycle = nil, nil, nil
	client.StartupProbe, client.LivenessProbe = nil, nil
	client.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{
		Command: []string{"bash", "-ec", "test -f /run/soperator-acceptance-commands-ready && test -S /run/munge/munge.socket.2"},
	}}}
	client.Env = slices.DeleteFunc(client.Env, func(env corev1.EnvVar) bool { return env.Name == "SOPERATOR_DOCKER_ENABLED" })
	client.Env = append(client.Env, corev1.EnvVar{Name: "SOPERATOR_DOCKER_ENABLED", Value: "false"})
	// This endpoint runs command clients, independently of product login limits and HPA.
	client.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")},
	}
	used := make(map[string]bool)
	for _, c := range append(slices.Clone(pod.Spec.Containers), pod.Spec.InitContainers...) {
		for _, mount := range c.VolumeMounts {
			used[mount.Name] = true
		}
	}
	pod.Spec.Volumes = slices.DeleteFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return !used[v.Name] })
	return pod, nil
}

func (p *commandPod) cleanup(ctx context.Context) error {
	if p.pod == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	kubectl := framework.NewKubectlClient(p.runtime)
	pod, exists, err := kubectl.PodIfPresent(ctx, framework.SoperatorNamespace, p.pod.Name)
	if err != nil || !exists {
		return err
	}
	if pod.Labels[commandPodRunLabel] != p.pod.Name {
		return fmt.Errorf("delete acceptance command pod %s: run ownership changed", p.pod.Name)
	}
	p.runtime.Logf("Deleting acceptance command pod %s after all scenario cleanup", p.pod.Name)
	_, err = p.runtime.Kubectl().Run(ctx, "delete", "pod", p.pod.Name, "-n", framework.SoperatorNamespace, "--wait=true", "--timeout=90s")
	return err
}

func withPodFile(pod *corev1.Pod, run func(string) error) (result error) {
	file, err := os.CreateTemp("", "soperator-acceptance-pod-*.json")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.Remove(file.Name())) }()
	err = json.NewEncoder(file).Encode(pod)
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return run(file.Name())
}
