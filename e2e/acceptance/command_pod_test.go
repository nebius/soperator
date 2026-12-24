package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cucumber/godog"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func TestCommandPodPreservesDeployedSetupWithoutJoiningProductWorkloads(t *testing.T) {
	for _, version := range []string{"5.0.0", "6.0.0"} {
		t.Run(version, func(t *testing.T) {
			login := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "login-0", UID: "product", Labels: map[string]string{
				"app.kubernetes.io/instance": "cluster", "app.kubernetes.io/component": "login"}},
				Spec: corev1.PodSpec{NodeName: "login-host", Hostname: "login-0", Subdomain: "login",
					Containers: []corev1.Container{{Name: "sshd", Image: "login:" + version,
						Command: []string{"/opt/bin/slurm/sshd_entrypoint.sh"}, Args: []string{"product-login"},
						Env:            []corev1.EnvVar{{Name: "SOPERATOR_DOCKER_ENABLED", Value: "true"}},
						ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{}}},
						VolumeMounts:   []corev1.VolumeMount{{Name: "jail", MountPath: "/mnt/jail"}}}},
					InitContainers: []corev1.Container{{Name: "munge"}, {Name: "sssd"}, {Name: "tailscale", VolumeMounts: []corev1.VolumeMount{{Name: "tailscale"}}}},
					Volumes:        []corev1.Volume{{Name: "jail", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "shared-jail"}}}, {Name: "tailscale"}},
				}}
			before := login.DeepCopy()
			pod, err := newCommandPod(login, "acceptance-command-unique")
			require.NoError(t, err)
			assert.Equal(t, before, &login)
			assert.Empty(t, pod.OwnerReferences)
			assert.Empty(t, pod.UID)
			assert.Equal(t, map[string]string{commandPodRunLabel: pod.Name}, pod.Labels)
			assert.Empty(t, pod.Spec.Hostname)
			assert.Empty(t, pod.Spec.Subdomain)
			assert.Equal(t, "login-host", pod.Spec.NodeName) // Keep resolved per-Pod PVCs mountable.
			assert.Equal(t, "login:"+version, pod.Spec.Containers[0].Image)
			client := pod.Spec.Containers[0]
			assert.Equal(t, []string{"bash", "-ec", commandPodStartup}, client.Command)
			assert.Empty(t, client.Args)
			assert.Contains(t, client.Env, corev1.EnvVar{Name: "SOPERATOR_DOCKER_ENABLED", Value: "false"})
			assert.Nil(t, client.ReadinessProbe.TCPSocket)
			assert.NotNil(t, client.ReadinessProbe.Exec)
			assert.NotContains(t, commandPodStartup, "dockerd")
			assert.NotContains(t, commandPodStartup, "supervisord")
			assert.NotContains(t, commandPodStartup, "/mnt/image-storage/docker")
			require.Len(t, pod.Spec.InitContainers, 2)
			assert.Equal(t, "munge", pod.Spec.InitContainers[0].Name)
			require.Len(t, pod.Spec.Volumes, 1)
			assert.Equal(t, "shared-jail", pod.Spec.Volumes[0].PersistentVolumeClaim.ClaimName)
		})
	}
}

func TestCommandPodStartupSyntax(t *testing.T) {
	command := exec.CommandContext(t.Context(), "bash", "-n")
	command.Stdin = strings.NewReader(commandPodStartup)
	output, err := command.CombinedOutput()
	require.NoError(t, err, "%s", output)
}

type commandPodTestRuntime struct {
	framework.Runtime
	kubectl framework.ArgsScope
}

func (r commandPodTestRuntime) Kubectl() framework.ArgsScope { return r.kubectl }

func TestCommandPodCleanupAfterFailedStartupAndCancellation(t *testing.T) {
	for _, ownershipChanged := range []bool{false, true} {
		t.Run(map[bool]string{false: "owned", true: "foreign"}[ownershipChanged], func(t *testing.T) {
			var created corev1.Pod
			var deleted bool
			startupErr := errors.New("create response lost")
			runtime := commandPodTestRuntime{Runtime: NewRuntime("", "soperator")}
			runtime.kubectl = framework.NewArgsScope(func(ctx context.Context, args ...string) (string, error) {
				require.NoError(t, ctx.Err())
				switch args[0] {
				case "create":
					data, err := os.ReadFile(args[2])
					require.NoError(t, err)
					require.NoError(t, json.Unmarshal(data, &created))
					return "", startupErr
				case "get":
					if args[1] == "pods" {
						return `{"items":[{"metadata":{"name":"login-0"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}]}`, nil
					}
					if args[2] == "login-0" {
						return `{"metadata":{"name":"login-0"},"spec":{"containers":[{"name":"sshd","image":"deployed-login"}]}}`, nil
					}
					if ownershipChanged {
						created.Labels = nil
					}
					data, err := json.Marshal(created)
					return string(data), err
				case "delete":
					deleted = true
					return "", nil
				default:
					t.Fatalf("unexpected command %v", args)
					return "", nil
				}
			})
			pod := &commandPod{runtime: runtime, cluster: "soperator"}
			_, err := pod.ensure(t.Context())
			require.ErrorIs(t, err, startupErr)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err = pod.cleanup(ctx)
			if ownershipChanged {
				require.ErrorContains(t, err, "ownership changed")
				assert.False(t, deleted)
			} else {
				require.NoError(t, err)
				assert.True(t, deleted)
			}
		})
	}
}

func TestStableCommandsContinueDuringLoginMutation(t *testing.T) {
	calls := stubKubectl(t, "echo executed\n")
	w := &world{slurmClusterName: "soperator", loginPodName: "login-0"}
	w.commands = &commandPod{runtime: w, pod: &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "acceptance-command-run"}}, ready: true}
	root := framework.WithLoginCoordination(t.Context())
	mutation := framework.WithScenarioLoginAccess(root)
	require.NoError(t, framework.AcquireLoginMutation(mutation))
	defer framework.FinishLoginAccess(mutation)
	reader, cancel := context.WithTimeout(framework.WithScenarioLoginAccess(root), 30*time.Millisecond)
	defer cancel()
	_, err := framework.Login(w).Run(reader, "ssh localhost true")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, err = w.Jail().Run(t.Context(), "sbatch owned-job")
	require.NoError(t, err)
	framework.FinishLoginAccess(mutation)
	reader = framework.WithScenarioLoginAccess(root)
	defer framework.FinishLoginAccess(reader)
	_, err = framework.Login(w).Run(reader, "ssh localhost true")
	require.NoError(t, err)
	data, err := os.ReadFile(calls)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], "acceptance-command-run -c sshd -- chroot /mnt/jail bash -lc sbatch")
	assert.Contains(t, lines[1], "login-0 -- chroot /mnt/jail bash -lc ssh localhost")
}

func TestRunnerKeepsOneCommandPodThroughAllScenarioCleanup(t *testing.T) {
	calls := stubKubectl(t, `
case "$1" in
create) cp "$3" "$E2E_TEST_KUBECTL_STATE" ;;
get)
    if [ "$2" = pods ]; then
        echo '{"items":[{"metadata":{"name":"login-0"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}]}'
    elif [ "$3" = login-0 ]; then
        echo '{"metadata":{"name":"login-0"},"spec":{"containers":[{"name":"sshd","image":"deployed-login"}]}}'
    else
        sed 's/"spec":/"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]},"spec":/' "$E2E_TEST_KUBECTL_STATE"
    fi
    ;;
exec) echo executed ;;
delete) ;;
*) exit 2 ;;
esac
`)
	suite := SuiteConfig{Name: "first", StableCommands: true,
		Source: testRunnableFeatureSource("features/endpoint.feature", "a stable command runs"),
		StepRegistrars: []StepRegistrar{func(sc *godog.ScenarioContext, _ *framework.ClusterInfo, runtime framework.Runtime) {
			sc.Step(`^a stable command runs$`, func(ctx context.Context) error {
				_, err := runtime.Jail().Run(ctx, "scenario-step")
				return err
			})
			sc.After(func(ctx context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
				_, err := runtime.Jail().Run(context.WithoutCancel(ctx), "scenario-cleanup")
				return ctx, err
			})
		}}}
	second := suite
	second.Name = "second"
	sequential := suite
	sequential.Name, sequential.StableCommands = "sequential", false
	runner, err := NewRunner(RunnerConfig{KubectlContext: "unused", TargetSoperatorVersion: "5.0.0",
		Runtime: NewRuntime("", "soperator"), Suites: []SuiteConfig{sequential, suite, second}})
	require.NoError(t, err)
	require.NoError(t, runner.Run(t.Context()))
	data, err := os.ReadFile(calls)
	require.NoError(t, err)
	log := string(data)
	assert.Equal(t, 1, strings.Count(log, "create -f"))
	assert.Equal(t, 1, strings.Count(log, "delete pod acceptance-command-"))
	assert.Equal(t, 3, strings.Count(log, "bash -lc scenario-cleanup"))
	assert.Less(t, strings.Index(log, "scenario-cleanup"), strings.Index(log, "create -f"))
	assert.Less(t, strings.LastIndex(log, "scenario-cleanup"), strings.Index(log, "delete pod"))
}

func TestRunnerDoesNotStartCommandPodForExcludedScenarios(t *testing.T) {
	for _, tag := range []string{"sequential", "heavy", "unstable", "manual"} {
		t.Run(tag, func(t *testing.T) {
			calls := stubKubectl(t, "echo unexpected kubectl call >&2; exit 1\n")
			var runs int
			suite := SuiteConfig{Name: "filtered", StableCommands: true, Concurrency: 8,
				ExcludeHeavy: true, ExcludeUnstable: true, ExcludeManual: true,
				Source:         FeatureSource{FS: fstest.MapFS{"features/filter.feature": {Data: []byte("Feature: filter\n  @" + tag + "\n  Scenario: selected\n    Given a passing step runs\n")}}, Paths: []string{"features/filter.feature"}},
				StepRegistrars: []StepRegistrar{testRunnableStepRegistrar(&runs)}}
			suites := []SuiteConfig{suite}
			if tag == "sequential" {
				suites = ConcurrentSuites(suite, 8)
			}
			runner, err := NewRunner(RunnerConfig{KubectlContext: "unused", TargetSoperatorVersion: "5.0.0",
				Runtime: NewRuntime("", "soperator"), Suites: suites})
			require.NoError(t, err)
			require.NoError(t, runner.Run(t.Context()))
			assert.NoFileExists(t, calls)
			if tag == "sequential" {
				assert.Equal(t, 1, runs)
			} else {
				assert.Zero(t, runs)
			}
		})
	}
}
